package nativeui

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (w *window) buildEdits(module windows.Handle) error {
	w.edits = map[string]uintptr{}
	w.shown = map[string]area{}
	h, _, e := gdi.NewProc("CreateFontW").Call(uintptr(-int(scale(15, w.k))), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(wide("Microsoft YaHei UI"))))
	if h == 0 {
		return e
	}
	w.font = h
	for i, k := range []string{"filter", "source", "hours", "port", "regions", "locked", "processes"} {
		flags := uintptr(0x40010080) // child, tab stop, single-line auto scroll
		if k == "source" {
			flags |= 0x20
		}
		if k == "hours" || k == "port" {
			flags |= 0x2000
		}
		ctrl, _, err := user.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(wide("EDIT"))), 0, flags,
			0, 0, 0, 0, w.hwnd, uintptr(100+i), uintptr(module), 0)
		if ctrl == 0 {
			return err
		}
		w.edits[k] = ctrl
		sendMessage.Call(ctrl, 0x30, h, 1)
		sendMessage.Call(ctrl, 0xc5, 18000, 0)
	}
	return nil
}
func (w *window) read(key string) string {
	h := w.edits[key]
	n, _, _ := getLength.Call(h)
	buf := make([]uint16, n+1)
	getText.Call(h, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return windows.UTF16ToString(buf)
}
func (w *window) set(key, value string) {
	setText.Call(w.edits[key], uintptr(unsafe.Pointer(wide(value))))
}
func (w *window) resetFields() {
	for k, v := range fields(w.v.State) {
		w.set(k, v)
	}
	w.v.Daily = w.v.State.DailyAuto
}
func (w *window) arrange() {
	for key, ctrl := range w.edits {
		var a area
		for _, entry := range w.buffer.edits {
			if entry.key == key {
				a = entry
				break
			}
		}
		if w.shown[key] == a {
			continue
		}
		w.shown[key] = a
		if a.key == "" {
			showWindow.Call(ctrl, 0)
			continue
		}
		p := func(i int) uintptr { return scale(i, w.k) }
		user.NewProc("MoveWindow").Call(ctrl, p(a.x+9), p(a.y+9), p(a.w-18), p(a.h-13), 1)
		showWindow.Call(ctrl, 8)
	}
}
func (w *window) key(target, k uintptr) bool {
	switch k {
	case 9: // tab through visible fields and links
		ch := w.buffer.edits
		items := len(w.buffer.hits) + len(ch)
		if items == 0 {
			return true
		}
		index := w.focused + len(ch)
		if target != w.hwnd {
			for i, a := range ch {
				if w.edits[a.key] == target {
					index = i
				}
			}
		} else if w.focused < 0 {
			index = -1
		}
		shift, _, _ := user.NewProc("GetKeyState").Call(16)
		if shift&0x8000 != 0 {
			index += items - 1
		} else {
			index++
		}
		index %= items
		if index < len(ch) {
			w.focused = -1
			setFocus.Call(w.edits[ch[index].key])
		} else {
			setFocus.Call(w.hwnd)
			w.focused = index - len(ch)
		}
		w.paint()
		return true
	case 13, 32:
		if target == w.hwnd && w.focused >= 0 && w.focused < len(w.buffer.hits) {
			w.invoke(w.buffer.hits[w.focused].key)
			return true
		}
		if k == 13 && target != w.hwnd && w.v.Page >= 2 {
			w.invoke("save")
			return true
		}
	case 27:
		if target != w.hwnd {
			setFocus.Call(w.hwnd)
		} else {
			w.closing = true
		}
		return true
	}
	return false
}

type openFile struct {
	Size                 uint32
	Owner, Instance      uintptr
	Filter, CustomFilter *uint16
	MaxCustom, Index     uint32
	File                 *uint16
	MaxFile              uint32
	Title                *uint16
	MaxTitle             uint32
	Initial, Caption     *uint16
	Flags                uint32
	Offset, Ext          uint16
	DefaultExtension     *uint16
	Param, Hook          uintptr
	Template             *uint16
	Reserved             uintptr
	Count, ExtraFlags    uint32
}

func browseYAML(owner uintptr) string {
	buf := make([]uint16, 32768)
	filter := []uint16{'Y', 'A', 'M', 'L', 0, '*', '.', 'y', 'a', 'm', 'l', ';', '*', '.', 'y', 'm', 'l', 0, 0}
	opt := openFile{Owner: owner, File: &buf[0], MaxFile: uint32(len(buf)), Filter: &filter[0], Index: 1, Caption: wide("选择 Clash 订阅文件"),
		Flags: 0x0088180c} // no recent files, Explorer, file/path must exist, no chdir
	opt.Size = uint32(unsafe.Sizeof(opt))
	ok, _, _ := windows.NewLazySystemDLL("comdlg32.dll").NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&opt)))
	runtime.KeepAlive(filter)
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}
