package nativeui

import (
	"context"
	"errors"
	"math"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"aisteadyclash/internal/desktop"
	"golang.org/x/sys/windows"
)

var (
	user        = windows.NewLazySystemDLL("user32.dll")
	gdi         = windows.NewLazySystemDLL("gdi32.dll")
	classProc   = windows.NewCallback(dispatch)
	active      atomic.Pointer[window]
	defProc     = user.NewProc("DefWindowProcW")
	postMessage = user.NewProc("PostMessageW")
	sendMessage = user.NewProc("SendMessageW")
	invalidate  = user.NewProc("InvalidateRect")
	showWindow  = user.NewProc("ShowWindow")
	setFocus    = user.NewProc("SetFocus")
	loadCursor  = user.NewProc("LoadCursorW")
	getText     = user.NewProc("GetWindowTextW")
	getLength   = user.NewProc("GetWindowTextLengthW")
	setText     = user.NewProc("SetWindowTextW")
)

const (
	redraw      = 0x8000 + 51
	completed   = redraw + 1
	dismiss     = redraw + 2
	restore     = redraw + 3
	detailed    = redraw + 4
	windowStyle = 0x02ca0000 // WS_CLIPCHILDREN, caption, system menu, minimize
)

type rect struct{ L, T, R, B int32 }
type paint struct {
	DC                 uintptr
	Erase              int32
	Area               rect
	Restore, IncUpdate int32
	Reserved           [32]byte
}
type class struct {
	Size, Style             uint32
	Proc                    uintptr
	ClassExtra, WindowExtra int32
	Module                  windows.Handle
	Icon, Cursor, Brush     uintptr
	Menu, Name              *uint16
	SmallIcon               uintptr
}
type message struct {
	Window  uintptr
	ID      uint32
	W, L    uintptr
	Time    uint32
	X, Y    int32
	Private uint32
}

func wide(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", " "))
	return p
}
func scale(n int, k float64) uintptr { return uintptr(math.Round(float64(n) * k)) }
func EnableDPI() {
	p := user.NewProc("SetProcessDpiAwarenessContext")
	if p.Find() == nil {
		if ok, _, _ := p.Call(^uintptr(3)); ok != 0 {
			return
		}
	}
	user.NewProc("SetProcessDPIAware").Call()
}

// Host exists for the lifetime of the tray. Native window resources exist
// only between Open and WM_CLOSE. The tray can wake it without polling.
type Host struct {
	Context context.Context
	Control Controls
	Web     func() error
	Alert   func(string)
	mu      sync.Mutex
	running bool
	group   sync.WaitGroup
}

func (h *Host) Open() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.Context.Err() != nil {
		return
	}
	if h.running {
		signal(restore)
		return
	}
	h.running = true
	h.group.Go(func() {
		w := &window{Host: h}
		err := w.run(nil)
		h.mu.Lock()
		h.running = false
		h.mu.Unlock()
		if err != nil && h.Context.Err() == nil {
			h.Alert(err.Error())
		}
		ReleaseBackground()
	})
}

// Return unused heap spans, then ask Windows to evict the idle UI's resident
// pages once. The OS may bring these pages back as soon as they are needed.
func ReleaseBackground() {
	debug.FreeOSMemory()
	_ = windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), ^uintptr(0), ^uintptr(0), 0)
}
func (h *Host) Wait() {
	h.mu.Lock()
	h.mu.Unlock()
	h.group.Wait()
}
func Update() { signal(redraw) }
func signal(msg uintptr) {
	if w := active.Load(); w != nil {
		if hwnd := w.handle.Load(); hwnd != 0 {
			postMessage.Call(hwnd, msg, 0, 0)
		}
	}
}

type result struct {
	cmd string
	err error
}
type window struct {
	*Host
	handle                        atomic.Uintptr
	hwnd                          uintptr
	k                             float64
	buffer                        *canvas
	v                             scene
	edits                         map[string]uintptr
	shown                         map[string]area
	font                          uintptr
	result                        chan result
	pending, closing, initialized bool
	pressed                       string
	focused                       int
	problem                       error
	stats                         chan snapshot
	resumed                       chan struct{}
	minimized                     atomic.Bool
}

// A non-nil ready callback is for a hidden integration test only.
func (w *window) run(ready func(*window)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !active.CompareAndSwap(nil, w) {
		return errors.New("客户端主窗口已存在。")
	}
	defer active.Store(nil)
	var module windows.Handle
	err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module)
	if err != nil {
		return err
	}
	cursor, _, _ := loadCursor.Call(0, 32512)
	icon, _, _ := user.NewProc("LoadIconW").Call(uintptr(module), 1)
	wc := class{Proc: classProc, Module: module, Cursor: cursor, Name: wide("AI-SteadyClash.Dashboard"), Icon: icon}
	wc.Size = uint32(unsafe.Sizeof(wc))
	atom, _, err := user.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return err
	}
	defer user.NewProc("UnregisterClassW").Call(atom, uintptr(module))
	dpi := uintptr(96)
	if p := user.NewProc("GetDpiForSystem"); p.Find() == nil {
		dpi, _, _ = p.Call()
	}
	var work rect
	if ok, _, _ := user.NewProc("SystemParametersInfoW").Call(48, 0, uintptr(unsafe.Pointer(&work)), 0); ok == 0 {
		work = rect{0, 0, 1024, 720}
	}
	w.k = min(float64(dpi)/96, float64(work.R-work.L-24)/1000, float64(work.B-work.T-64)/700)
	w.k = max(.5, w.k)
	var r = rect{R: int32(scale(1000, w.k)), B: int32(scale(700, w.k))}
	adj := user.NewProc("AdjustWindowRectExForDpi")
	if adj.Find() == nil {
		adj.Call(uintptr(unsafe.Pointer(&r)), windowStyle, 0, 0, dpi)
	} else {
		user.NewProc("AdjustWindowRectEx").Call(uintptr(unsafe.Pointer(&r)), windowStyle, 0, 0)
	}
	width, height := r.R-r.L, r.B-r.T
	left, top := (work.R+work.L-width)/2, (work.B+work.T-height)/2
	h, _, err := user.NewProc("CreateWindowExW").Call(0, atom, uintptr(unsafe.Pointer(wide("AI-SteadyClash"))),
		windowStyle, uintptr(left), uintptr(top), uintptr(width), uintptr(height), 0, 0, uintptr(module), 0)
	if h == 0 {
		return err
	}
	w.hwnd = h
	w.handle.Store(h)
	defer w.handle.Store(0)
	defer w.free()
	if w.buffer, err = newCanvas(w.k); err != nil {
		return err
	}
	w.result = make(chan result, 1)
	w.focused = -1
	if err = w.buildEdits(module); err != nil {
		return err
	}
	w.refresh()
	stop := context.AfterFunc(w.Context, func() { postMessage.Call(h, dismiss, 0, 0) })
	defer stop()
	if ready == nil {
		display, closeDisplay := context.WithCancel(w.Context)
		defer closeDisplay()
		w.stats = make(chan snapshot, 1)
		w.resumed = make(chan struct{}, 1)
		go w.sample(display)
	}
	if ready != nil {
		ready(w)
	} else {
		showWindow.Call(h, 5)
		user.NewProc("UpdateWindow").Call(h)
	}
	var msg message
	get := user.NewProc("GetMessageW")
	translate, send := user.NewProc("TranslateMessage"), user.NewProc("DispatchMessageW")
	for !w.closing && w.Context.Err() == nil {
		n, _, e := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(n) == -1 {
			return e
		}
		if n == 0 {
			break
		}
		if msg.ID == 0x100 && w.key(msg.Window, msg.W) {
			continue
		}
		translate.Call(uintptr(unsafe.Pointer(&msg)))
		send.Call(uintptr(unsafe.Pointer(&msg)))
	}
	return w.problem
}
func (w *window) free() {
	user.NewProc("DestroyWindow").Call(w.hwnd)
	if w.buffer != nil {
		w.buffer.close()
	}
	if w.font != 0 {
		gdi.NewProc("DeleteObject").Call(w.font)
	}
}

func dispatch(hwnd, msg, a, b uintptr) uintptr {
	w := active.Load()
	if w != nil && w.hwnd == hwnd && w.buffer != nil {
		switch msg {
		case 0x10, 0x2, dismiss:
			w.closing = true
		case restore:
			showWindow.Call(hwnd, 9)
			user.NewProc("SetForegroundWindow").Call(hwnd)
		case 5: // WM_SIZE
			if w.minimized.Swap(a == 1) && a != 1 {
				select {
				case w.resumed <- struct{}{}:
				default:
				}
			}
		case detailed:
			select {
			case sample := <-w.stats:
				w.v.Details = sample.details
				w.v.WorkingSet = sample.memory
				// Refresh expired cooldowns without scheduling background work.
				for _, c := range w.v.State.Candidates {
					if c.CooldownUntil != "" && expired(c.CooldownUntil) {
						w.v.State = w.Control.Snapshot()
						w.v.State.Busy = w.v.State.Busy || w.pending
						break
					}
				}
				w.fixOffset()
				w.paint()
			default:
			}
		case redraw:
			w.refresh()
		case completed:
			select {
			case res := <-w.result:
				w.finish(res)
			default:
			}
		case 0x14:
			return 1
		case 0xf:
			var ps paint
			dc, _, _ := user.NewProc("BeginPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			if dc != 0 {
				w.buffer.blit(dc)
			}
			user.NewProc("EndPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		case 0x111: // EN_CHANGE
			if a>>16 == 0x300 && b == w.edits["filter"] && w.v.Page == 1 {
				w.v.Filter = w.read("filter")
				w.v.Offset = 0
				w.paint()
			}
		case 0x200, 0x201, 0x202:
			x, y := int(float64(int16(b))/w.k), int(float64(int16(b>>16))/w.k)
			key := w.buffer.at(x, y)
			if msg == 0x200 {
				if key != "" {
					hand, _, _ := loadCursor.Call(0, 32649)
					user.NewProc("SetCursor").Call(hand)
				}
				if key != w.v.Hover {
					w.v.Hover = key
					w.paint()
				}
			} else if msg == 0x201 {
				setFocus.Call(hwnd)
				w.focused = -1
				w.pressed = key
				user.NewProc("SetCapture").Call(hwnd)
			} else {
				down := w.pressed
				w.pressed = ""
				user.NewProc("ReleaseCapture").Call()
				if key != "" && key == down {
					w.invoke(key)
				}
			}
		case 0x20a:
			if w.v.Page == 1 || w.v.Page == 4 || w.v.Page == 6 || w.v.Page == 7 {
				if int16(a>>16) < 0 {
					w.invoke("more")
				} else {
					w.invoke("prev")
				}
			}
		case 0x133: // WM_CTLCOLOREDIT
			gdi.NewProc("SetTextColor").Call(a, 0x46301a)
			gdi.NewProc("SetBkColor").Call(a, 0xffffff)
			brush, _, _ := gdi.NewProc("GetStockObject").Call(0)
			return brush
		default:
			r, _, _ := defProc.Call(hwnd, msg, a, b)
			return r
		}
		return 0
	}
	r, _, _ := defProc.Call(hwnd, msg, a, b)
	return r
}

func (w *window) paint() {
	c := w.buffer
	c.hits, c.edits = c.hits[:0], c.edits[:0]
	draw(c, w.v)
	if i := w.focused; i >= 0 && i < len(c.hits) {
		a := c.hits[i]
		c.line(a.x+6, a.y+a.h-2, a.x+a.w-6, a.y+a.h-2, 2, 0x119b93)
	}
	w.arrange()
	invalidate.Call(w.hwnd, 0, 0)
}
func (w *window) refresh() {
	old := w.v.State
	w.v.State = w.Control.Snapshot()
	if !w.initialized || (!old.Configured && w.v.State.Configured) || (w.v.Page < 2 && !w.pending) {
		w.resetFields()
		w.initialized = true
	}
	if w.v.State.Error != "" && !w.pending {
		w.v.Notice = ""
	}
	w.fixOffset()
	w.v.State.Busy = w.v.State.Busy || w.pending
	w.paint()
}
func (w *window) invoke(cmd string) {
	if w.pending {
		return
	}
	w.v.Notice = ""
	switch {
	case strings.HasPrefix(cmd, "page:"):
		n, err := strconv.Atoi(cmd[5:])
		if err != nil || n < 0 || n > 7 {
			return
		}
		if n != w.v.Page {
			w.v.Page = n
			w.focused = -1
			w.v.Offset = 0
			w.v.Hover = ""
			w.resetFields()
		}
	case strings.HasPrefix(cmd, "scope:"):
		w.v.Scope, _ = strconv.Atoi(strings.TrimPrefix(cmd, "scope:"))
		w.v.Offset = 0
	case cmd == "prev":
		_, step := w.limits()
		w.v.Offset = max(0, w.v.Offset-step)
	case cmd == "more":
		count, step := w.limits()
		if w.v.Offset+step < count {
			w.v.Offset += step
		}
	case cmd == "daily":
		w.v.Daily = !w.v.Daily
	case cmd == "browse":
		if file := browseYAML(w.hwnd); file != "" {
			w.set("source", file)
			w.v.Notice = "已选择文件，点击保存后导入。"
		}
	default:
		var a desktop.Action
		var err error
		if cmd != "web" {
			a, err = action(cmd, w.v, w.read)
			if err != nil {
				w.v.Notice = err.Error()
				w.paint()
				return
			}
		}
		w.pending = true
		w.v.State.Busy = true
		go func() {
			var e error
			if cmd == "web" {
				e = w.Web()
			} else {
				e = w.Control.Do(w.Context, a)
			}
			w.result <- result{cmd, e}
			if active.Load() == w {
				postMessage.Call(w.hwnd, completed, 0, 0)
			}
		}()
	}
	w.paint()
}
func (w *window) finish(r result) {
	w.pending = false
	w.v.State = w.Control.Snapshot()
	if r.err != nil {
		w.v.Notice = ""
		w.v.State.Error = r.err.Error()
	} else {
		if r.cmd == "save" {
			w.resetFields()
			if w.v.Page == 2 && w.v.State.Running {
				w.v.Page = 0
				w.focused = -1
			}
		}
		w.v.Notice = map[string]string{"next": "已切换同区节点，原节点冷却 30 分钟。", "save": "设置已加密保存。", "refresh": "订阅已更新。", "retry": "检测已完成。"}[r.cmd]
		if strings.HasPrefix(r.cmd, "pick:") {
			w.v.Notice = "指定节点已通过双探针，新的 AI 连接将使用该节点。"
		}
		if w.v.State.Error != "" {
			w.v.Notice = ""
		}
	}
	w.paint()
}
