package tray

import (
	"encoding/binary"
	"math"
)

// IconICO renders the same pulse glyph used in the notification area at
// multiple resolutions for Windows executable resource build tools.
func IconICO() []byte {
	sizes := [...]int{16, 32, 48, 128, 256}
	result := make([]byte, 6+16*len(sizes))
	result[2], result[4] = 1, byte(len(sizes))
	for i, size := range sizes {
		entry := result[6+16*i:]
		entry[0], entry[1] = byte(size), byte(size)
		entry[4], entry[6] = 1, 32
		bitmap := iconDIB(size)
		binary.LittleEndian.PutUint32(entry[8:], uint32(len(bitmap)))
		binary.LittleEndian.PutUint32(entry[12:], uint32(len(result)))
		result = append(result, bitmap...)
	}
	return result
}

// An RT_ICON contains a bottom-up 32-bit BGRA bitmap followed by a 1-bit
// transparency mask. Both planes count towards the height in the DIB header.
func iconDIB(size int) []byte {
	stride := ((size + 31) / 32) * 4
	buf := make([]byte, 40+size*(size*4+stride))
	buf[0], buf[12], buf[14] = 40, 1, 32
	binary.LittleEndian.PutUint32(buf[4:], uint32(size))
	binary.LittleEndian.PutUint32(buf[8:], uint32(2*size))
	mask := buf[40+size*size*4:]
	// Subpixel coverage keeps the sharp bends legible at taskbar sizes.
	for y := range size {
		row := size - y - 1
		for x := range size {
			var red, green, blue, count int
			for sy := range 4 {
				for sx := range 4 {
					u := (float64(4*x+sx) + .5) * 8 / float64(size)
					v := (float64(4*y+sy) + .5) * 8 / float64(size)
					r, g, b, opaque := pixel(u, v)
					if opaque {
						red += r
						green += g
						blue += b
						count++
					}
				}
			}
			if count == 0 {
				mask[row*stride+x/8] |= 128 >> (x % 8)
				continue
			}
			p := buf[40+4*(row*size+x):]
			p[0], p[1], p[2], p[3] = byte(blue/count), byte(green/count), byte(red/count), byte((count*255+8)/16)
		}
	}
	return buf
}

func pixel(x, y float64) (int, int, int, bool) {
	dx, dy := max(math.Abs(x-16)-8, 0), max(math.Abs(y-16)-8, 0)
	if dx*dx+dy*dy > 64 {
		return 0, 0, 0, false
	}
	path := [...][2]float64{{4.5, 17}, {9, 17}, {13, 7.5}, {18.5, 24.5}, {22, 15}, {27.5, 15}}
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		vx, vy := b[0]-a[0], b[1]-a[1]
		px, py := x-a[0], y-a[1]
		t := min(1, max(0, (px*vx+py*vy)/(vx*vx+vy*vy)))
		rx, ry := px-t*vx, py-t*vy
		if rx*rx+ry*ry <= 2.9 {
			return 13, 36, 58, true
		}
	}
	t := (x + 2*y) / 96
	return 101 - int(89*t), 246 - int(55*t), 210 - int(19*t), true
}
