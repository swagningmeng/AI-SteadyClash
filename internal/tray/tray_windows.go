package tray

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	register        = user32.NewProc("RegisterClassExW")
	unregister      = user32.NewProc("UnregisterClassW")
	registerMessage = user32.NewProc("RegisterWindowMessageW")
	makeWindow      = user32.NewProc("CreateWindowExW")
	destroyWindow   = user32.NewProc("DestroyWindow")
	defaultProc     = user32.NewProc("DefWindowProcW")
	post            = user32.NewProc("PostMessageW")
	getMessage      = user32.NewProc("GetMessageW")
	translate       = user32.NewProc("TranslateMessage")
	dispatch        = user32.NewProc("DispatchMessageW")
	createIcon      = user32.NewProc("CreateIconFromResourceEx")
	destroyIcon     = user32.NewProc("DestroyIcon")
	makeMenu        = user32.NewProc("CreatePopupMenu")
	appendMenu      = user32.NewProc("AppendMenuW")
	deleteMenu      = user32.NewProc("DestroyMenu")
	cursorPos       = user32.NewProc("GetCursorPos")
	foreground      = user32.NewProc("SetForegroundWindow")
	track           = user32.NewProc("TrackPopupMenu")
	endMenu         = user32.NewProc("EndMenu")
	notify          = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
	callback        = windows.NewCallback(windowProc)
	current         atomic.Pointer[window]
)

const (
	wmTray        = 0x8001 // WM_APP+1
	wmRefresh     = 0x8002
	wmStop        = 0x8003
	wmClose       = 0x10
	wmEndSession  = 0x16
	wmContextMenu = 0x7b
	ninSelect     = 0x400
	ninKeySelect  = 0x401
	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4
	nifMessage    = 1
	nifIcon       = 2
	nifTip        = 4
	nifShowTip    = 0x80
)

type windowClass struct {
	Size, Style              uint32
	Proc                     uintptr
	ClassExtra, WindowExtra  int32
	Instance                 windows.Handle
	Icon, Cursor, Background uintptr
	MenuName, ClassName      *uint16
	SmallIcon                uintptr
}

type point struct{ X, Y int32 }
type message struct {
	Window  uintptr
	ID      uint32
	W, L    uintptr
	Time    uint32
	Point   point
	Private uint32
}

type notifyData struct {
	Size                uint32
	Window              uintptr
	ID, Flags, Callback uint32
	Icon                uintptr
	Tip                 [128]uint16
	State, StateMask    uint32
	Info                [256]uint16
	Version             uint32
	InfoTitle           [64]uint16
	InfoFlags           uint32
	GUID                windows.GUID
	BalloonIcon         uintptr
}

type window struct {
	Menu
	hwnd      atomic.Uintptr
	taskbar   uintptr
	data      notifyData
	popupOpen bool
	err       error
}

func wide(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", " "))
	return p
}

// Update posts a redraw request and never calls Snapshot on the caller's
// thread. Repeated requests with unchanged text skip shell IPC.
func Update() {
	if w := current.Load(); w != nil {
		if h := w.hwnd.Load(); h != 0 {
			post.Call(h, wmRefresh, 0, 0)
		}
	}
}

// Run owns a hidden top-level window so Explorer's TaskbarCreated broadcast
// reaches the app. It sleeps in GetMessageW until an event or cancellation.
func Run(ctx context.Context, menu Menu) error {
	if menu.Snapshot == nil || menu.Action == nil {
		return errors.New("tray callbacks are required")
	}
	if ctx.Err() != nil {
		return nil
	}
	w := &window{Menu: menu}
	if !current.CompareAndSwap(nil, w) {
		return errors.New("tray already running")
	}
	defer current.Store(nil)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var module windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module); err != nil {
		return err
	}
	var err error
	w.taskbar, _, err = registerMessage.Call(uintptr(unsafe.Pointer(wide("TaskbarCreated"))))
	if w.taskbar == 0 {
		return fmt.Errorf("register TaskbarCreated: %w", err)
	}
	class := windowClass{Proc: callback, Instance: module, ClassName: wide("AI-SteadyClash.Tray")}
	class.Size = uint32(unsafe.Sizeof(class))
	atom, _, err := register.Call(uintptr(unsafe.Pointer(&class)))
	if atom == 0 {
		return fmt.Errorf("register tray window: %w", err)
	}
	defer unregister.Call(atom, uintptr(module))
	h, _, err := makeWindow.Call(0, atom, 0, 0, 0, 0, 0, 0, 0, 0, uintptr(module), 0)
	if h == 0 {
		return fmt.Errorf("create tray window: %w", err)
	}
	defer destroyWindow.Call(h)

	dib := iconDIB(32)
	ico, _, err := createIcon.Call(uintptr(unsafe.Pointer(&dib[0])), uintptr(len(dib)), 1, 0x30000, 32, 32, 0)
	if ico == 0 {
		return fmt.Errorf("create tray icon: %w", err)
	}
	defer destroyIcon.Call(ico)
	w.data = notifyData{Window: h, ID: 1, Callback: wmTray, Icon: ico}
	w.data.Size = uint32(unsafe.Sizeof(w.data))
	w.hwnd.Store(h)
	defer w.hwnd.Store(0)
	defer w.shell(nimDelete)
	if err = w.add(); err != nil {
		return err
	}

	// Stop even with a native context menu open (nested message pump).
	stop := context.AfterFunc(ctx, func() { post.Call(h, wmStop, 0, 0) })
	defer stop()
	var msg message
	for ctx.Err() == nil && w.err == nil {
		r, _, e := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) == -1 {
			return fmt.Errorf("tray message loop: %w", e)
		}
		if r == 0 {
			break
		}
		translate.Call(uintptr(unsafe.Pointer(&msg)))
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return w.err
}

func (w *window) shell(op uintptr) bool {
	ok, _, _ := notify.Call(op, uintptr(unsafe.Pointer(&w.data)))
	return ok != 0
}

func (w *window) add() error {
	w.data.Flags = nifMessage | nifIcon | nifTip | nifShowTip
	w.data.Tip = tooltip(w.Snapshot())
	if !w.shell(nimAdd) {
		return errors.New("Windows Explorer 无法添加托盘图标")
	}
	w.data.Version = 4
	if !w.shell(nimSetVersion) {
		return errors.New("Windows 托盘版本设置失败")
	}
	return nil
}

func windowProc(h, id, a, b uintptr) uintptr {
	if w := current.Load(); w != nil && w.hwnd.Load() == h {
		switch id {
		case wmStop:
			if w.popupOpen {
				endMenu.Call()
			}
		case wmClose, wmEndSession:
			if id == wmClose || a != 0 {
				w.Action("quit")
			}
		case w.taskbar:
			w.err = w.add()
		case wmRefresh:
			tip := tooltip(w.Snapshot())
			if tip != w.data.Tip {
				w.data.Tip = tip
				w.data.Flags = nifTip | nifShowTip
				w.shell(nimModify)
			}
		case wmTray:
			if uint16(b>>16) != 1 {
				return 0
			}
			switch uint16(b) {
			case wmContextMenu:
				if !w.popupOpen {
					w.popup()
				}
			case ninSelect, ninKeySelect:
				w.Action("open")
			}
		default:
			r, _, _ := defaultProc.Call(h, id, a, b)
			return r
		}
		return 0
	}
	r, _, _ := defaultProc.Call(h, id, a, b)
	return r
}

func (w *window) popup() {
	popup, _, _ := makeMenu.Call()
	if popup == 0 {
		return
	}
	w.popupOpen = true
	defer func() { w.popupOpen = false }()
	defer deleteMenu.Call(popup)
	const (
		separator   = 0x800
		checked     = 0x8
		greyed      = 0x1
		returnCmd   = 0x100
		rightButton = 0x2
	)
	rows := items(w.Snapshot())
	for i, row := range rows {
		var flags uintptr
		if row.action == "" {
			flags |= separator
		}
		if row.checked {
			flags |= checked
		}
		if row.disabled {
			flags |= greyed
		}
		ok, _, _ := appendMenu.Call(popup, flags, uintptr(i+1), uintptr(unsafe.Pointer(wide(row.label))))
		if ok == 0 {
			return
		}
	}
	var pt point
	if ok, _, _ := cursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		return
	}
	h := w.data.Window
	// Win32 requires a foreground owner before and a benign message after
	// TrackPopupMenu, for reliable dismissal on subsequent invocations.
	foreground.Call(h)
	id, _, _ := track.Call(popup, returnCmd|rightButton, uintptr(pt.X), uintptr(pt.Y), 0, h, 0)
	post.Call(h, 0, 0, 0)
	if id > 0 && id <= uintptr(len(rows)) {
		row := rows[id-1]
		if !row.disabled && row.action != "" {
			w.Action(row.action)
		}
	}
}

// OpenConsole delegates only the fixed local URL to the default browser.
func OpenConsole() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil || errors.Is(err, windows.Errno(1)) {
		defer windows.CoUninitialize()
	}
	return windows.ShellExecute(0, wide("open"), wide("http://127.0.0.1:17890/"), nil, nil, windows.SW_SHOWNORMAL)
}

// Alert shows a user-facing diagnostic even in a windowsgui build.
func Alert(message string) {
	windows.MessageBox(0, wide(message), wide("AI-SteadyClash"), windows.MB_OK|windows.MB_ICONWARNING)
}
