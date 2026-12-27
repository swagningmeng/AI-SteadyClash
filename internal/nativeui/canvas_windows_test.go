package nativeui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"testing"
)

// Exercise GDI against an offscreen destination DC, without a visible window.
func TestCanvasOffscreen(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if _, err := newCanvas(0); err == nil {
		t.Fatal("zero scale accepted")
	}
	c, err := newCanvas(1.25)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	dest, err := newCanvas(1.25)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.close()
	c.box(0, 0, 1000, 700, 0, 0xe5f8fb)
	c.box(20, 20, 56, 48, 12, 0x11bbcc)
	c.line(24, 40, 68, 40, 2, 0x141963)
	c.text(100, 20, 140, 30, 16, true, 0x223355, "稳流锁区 & 需要截断的附加文字")
	c.center(100, 60, 140, 30, 16, false, 0x223355, "AI")
	c.center(100, 100, 140, 30, 16, false, 0x223355, "AI")
	if len(c.fonts) != 2 {
		t.Fatalf("cached fonts: %d", len(c.fonts))
	}
	c.blit(dest.dc)
	var buf bytes.Buffer
	if err = dest.png(&buf); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 1250, 875) {
		t.Fatal(img.Bounds())
	}
	bg := color.RGBA{0xe5, 0xf8, 0xfb, 255}
	for pos, want := range map[image.Point]color.RGBA{
		{1249, 874}: bg, {25, 25}: bg, {45, 45}: {0x11, 0xbb, 0xcc, 255}, {45, 50}: {0x14, 0x19, 0x63, 255},
		{94, 56}: {0x11, 0xbb, 0xcc, 255}, {56, 84}: {0x11, 0xbb, 0xcc, 255}, {95, 56}: bg, {56, 85}: bg,
	} {
		if got := img.At(pos.X, pos.Y); got != want {
			t.Errorf("%v pixel %v, want %v", pos, got, want)
		}
	}
	for _, r := range []image.Rectangle{image.Rect(125, 25, 300, 63), image.Rect(196, 75, 230, 113)} {
		ink := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if img.At(x, y) != bg {
					ink++
				}
			}
		}
		if ink < 16 {
			t.Errorf("no text in %v", r)
		}
	}
	dest.close()
	if err = dest.png(&buf); err == nil {
		t.Fatal("read released pixels")
	}
}
