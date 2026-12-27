package nativeui

import (
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdiDLL        = windows.NewLazySystemDLL("gdi32.dll")
	gdiCreateDC   = gdiDLL.NewProc("CreateCompatibleDC")
	gdiDeleteDC   = gdiDLL.NewProc("DeleteDC")
	gdiCreateDIB  = gdiDLL.NewProc("CreateDIBSection")
	gdiCreateFont = gdiDLL.NewProc("CreateFontW")
	gdiCreatePen  = gdiDLL.NewProc("CreatePen")
	gdiStock      = gdiDLL.NewProc("GetStockObject")
	gdiSelect     = gdiDLL.NewProc("SelectObject")
	gdiDelete     = gdiDLL.NewProc("DeleteObject")
	gdiSetBrush   = gdiDLL.NewProc("SetDCBrushColor")
	gdiSetText    = gdiDLL.NewProc("SetTextColor")
	gdiSetBk      = gdiDLL.NewProc("SetBkMode")
	gdiRect       = gdiDLL.NewProc("Rectangle")
	gdiRoundRect  = gdiDLL.NewProc("RoundRect")
	gdiMove       = gdiDLL.NewProc("MoveToEx")
	gdiLine       = gdiDLL.NewProc("LineTo")
	gdiBlit       = gdiDLL.NewProc("BitBlt")
	gdiFlush      = gdiDLL.NewProc("GdiFlush")
	gdiText       = windows.NewLazySystemDLL("user32.dll").NewProc("DrawTextW")
)

type gdiHeader struct {
	Size                    uint32
	Width, Height           int32
	Planes, Bits            uint16
	Compression, ImageBytes uint32
	XPels, YPels            int32
	Used, Important         uint32
}

type gdiTypeface struct {
	height int
	bold   bool
}

// The owner must create, use and release the memory DC on one locked OS thread.
// layout is rebuilt by the UI for the same frame as the offscreen pixels.
type canvas struct {
	layout
	k                    float64
	dc, bitmap, previous uintptr
	width, height        int
	pixels               *byte
	fonts                map[gdiTypeface]uintptr
}

func newCanvas(k float64) (*canvas, error) {
	if !(k > 0 && k <= 8) {
		return nil, errors.New("invalid canvas scale")
	}
	c := &canvas{k: k, fonts: make(map[gdiTypeface]uintptr)}
	c.width, c.height = c.gdiPx(1000), c.gdiPx(700)
	if c.width < 1 || c.height < 1 {
		return nil, errors.New("empty canvas")
	}
	var err error
	c.dc, _, err = gdiCreateDC.Call(0)
	if c.dc == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC: %w", err)
	}
	header := gdiHeader{Width: int32(c.width), Height: -int32(c.height), Planes: 1, Bits: 32}
	header.Size = uint32(unsafe.Sizeof(header))
	c.bitmap, _, err = gdiCreateDIB.Call(c.dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&c.pixels)), 0, 0)
	if c.bitmap == 0 || c.pixels == nil {
		c.close()
		return nil, fmt.Errorf("CreateDIBSection: %w", err)
	}
	c.previous, _, err = gdiSelect.Call(c.dc, c.bitmap)
	if c.previous == 0 {
		c.close()
		return nil, fmt.Errorf("select canvas bitmap: %w", err)
	}
	// Stock objects are owned by Windows, and only the brush color changes.
	brush, _, _ := gdiStock.Call(18) // DC_BRUSH
	pen, _, _ := gdiStock.Call(8)    // NULL_PEN
	gdiSelect.Call(c.dc, brush)
	gdiSelect.Call(c.dc, pen)
	gdiSetBk.Call(c.dc, 1) // TRANSPARENT
	return c, nil
}

func (c *canvas) close() {
	if c == nil || c.dc == 0 {
		return
	}
	if c.previous != 0 {
		gdiSelect.Call(c.dc, c.previous)
	}
	gdiDeleteDC.Call(c.dc)
	if c.bitmap != 0 {
		gdiDelete.Call(c.bitmap)
	}
	for _, font := range c.fonts {
		gdiDelete.Call(font)
	}
	c.dc, c.bitmap, c.previous = 0, 0, 0
	c.fonts, c.pixels = nil, nil
}

func (c *canvas) gdiPx(n int) int { return int(math.Round(float64(n) * c.k)) }

// COLORREF stores red in the low byte, unlike the UI's 0xRRGGBB.
func gdiRGB(rgb int) uintptr {
	return uintptr((rgb&255)<<16 | rgb&0xff00 | (rgb>>16)&255)
}

func (c *canvas) box(x, y, w, h, r, color int) {
	if w <= 0 || h <= 0 {
		return
	}
	left, top, right, bottom := c.gdiPx(x), c.gdiPx(y), c.gdiPx(x+w), c.gdiPx(y+h)
	gdiSetBrush.Call(c.dc, gdiRGB(color))
	diameter := min(right-left, bottom-top, c.gdiPx(2*r))
	// With NULL_PEN, GDI trims one additional pixel from both dimensions.
	// Compensate so adjacent fills meet at the exact layout boundary.
	right++
	bottom++
	if diameter < 2 {
		gdiRect.Call(c.dc, uintptr(left), uintptr(top), uintptr(right), uintptr(bottom))
		return
	}
	gdiRoundRect.Call(c.dc, uintptr(left), uintptr(top), uintptr(right), uintptr(bottom), uintptr(diameter), uintptr(diameter))
}

func (c *canvas) line(x1, y1, x2, y2, width, color int) {
	pen, _, _ := gdiCreatePen.Call(0, uintptr(max(1, c.gdiPx(width))), gdiRGB(color))
	if pen == 0 {
		return
	}
	defer gdiDelete.Call(pen)
	prev, _, _ := gdiSelect.Call(c.dc, pen)
	if prev == 0 {
		return
	}
	gdiMove.Call(c.dc, uintptr(c.gdiPx(x1)), uintptr(c.gdiPx(y1)), 0)
	gdiLine.Call(c.dc, uintptr(c.gdiPx(x2)), uintptr(c.gdiPx(y2)))
	gdiSelect.Call(c.dc, prev)
}

func (c *canvas) gdiFont(size int, bold bool) uintptr {
	key := gdiTypeface{max(1, c.gdiPx(size)), bold}
	if f := c.fonts[key]; f != 0 {
		return f
	}
	weight := uintptr(400)
	if bold {
		weight = 700
	}
	name, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
	// Negative height specifies glyph size. Use ClearType for small labels.
	f, _, _ := gdiCreateFont.Call(uintptr(-key.height), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(name)))
	if f != 0 {
		c.fonts[key] = f
	}
	return f
}

func (c *canvas) text(x, y, w, h, size int, bold bool, color int, s string) {
	c.gdiLabel(x, y, w, h, size, bold, color, s, 0)
}

func (c *canvas) center(x, y, w, h, size int, bold bool, color int, s string) {
	c.gdiLabel(x, y, w, h, size, bold, color, s, 1) // DT_CENTER
}

func (c *canvas) gdiLabel(x, y, w, h, size int, bold bool, color int, s string, align uintptr) {
	if s == "" || w <= 0 || h <= 0 {
		return
	}
	buf, _ := windows.UTF16FromString(strings.ReplaceAll(s, "\x00", " "))
	rect := [4]int32{int32(c.gdiPx(x)), int32(c.gdiPx(y)), int32(c.gdiPx(x + w)), int32(c.gdiPx(y + h))}
	if f := c.gdiFont(size, bold); f != 0 {
		gdiSelect.Call(c.dc, f)
	}
	gdiSetText.Call(c.dc, gdiRGB(color))
	const flags = 0x4 | 0x20 | 0x800 | 0x8000 // VCENTER, SINGLELINE, NOPREFIX, END_ELLIPSIS
	gdiText.Call(c.dc, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)-1), uintptr(unsafe.Pointer(&rect)), flags|align)
}

func (c *canvas) blit(hdc uintptr) {
	gdiBlit.Call(hdc, 0, 0, uintptr(c.width), uintptr(c.height), c.dc, 0, 0, 0x00cc0020) // SRCCOPY
}

// png exports only this in-memory frame. It never reads the desktop.
func (c *canvas) png(w io.Writer) error {
	if c.pixels == nil {
		return errors.New("canvas is closed")
	}
	if ok, _, _ := gdiFlush.Call(); ok == 0 {
		return errors.New("GDI could not finish drawing")
	}
	out := image.NewRGBA(image.Rect(0, 0, c.width, c.height))
	bgr := unsafe.Slice(c.pixels, len(out.Pix))
	for i := 0; i < len(bgr); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = bgr[i+2], bgr[i+1], bgr[i], 255
	}
	return png.Encode(w, out)
}
