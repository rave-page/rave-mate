package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
)

// iconARGB converts a PNG to the Linux tray host's icon file: u32be width, u32be height, then
// size*size ARGB32 pixels in network byte order (StatusNotifierItem IconPixmap), box-downscaled to
// size. nil = undecodable.
func iconARGB(pngBytes []byte, size int) []byte {
	src, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil || size <= 0 {
		return nil
	}
	b := src.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil
	}
	out := make([]byte, 8, 8+size*size*4)
	binary.BigEndian.PutUint32(out[0:], uint32(size))
	binary.BigEndian.PutUint32(out[4:], uint32(size))
	for y := 0; y < size; y++ {
		y0, y1 := b.Min.Y+y*b.Dy()/size, b.Min.Y+(y+1)*b.Dy()/size
		for x := 0; x < size; x++ {
			x0, x1 := b.Min.X+x*b.Dx()/size, b.Min.X+(x+1)*b.Dx()/size
			out = append(out, boxARGB(src, x0, y0, max(x1, x0+1), max(y1, y0+1))...)
		}
	}
	return out
}

// boxARGB averages src over [x0,x1)x[y0,y1) and returns straight-alpha A,R,G,B.
func boxARGB(src image.Image, x0, y0, x1, y1 int) []byte {
	var r, g, b, a, n uint64
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			pr, pg, pb, pa := src.At(x, y).RGBA() // premultiplied, 16 bit
			r, g, b, a, n = r+uint64(pr), g+uint64(pg), b+uint64(pb), a+uint64(pa), n+1
		}
	}
	if n == 0 || a == 0 {
		return []byte{0, 0, 0, 0}
	}
	un := func(c uint64) byte { return byte(min(c*255/a, 255)) } // un-premultiply
	return []byte{byte(a / n >> 8), un(r), un(g), un(b)}
}
