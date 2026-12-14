package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestIconARGB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			c := color.NRGBA{R: 255, G: 8, B: 100, A: 255}
			if x >= 4 {
				c = color.NRGBA{} // transparent right half
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	out := iconARGB(buf.Bytes(), 2)
	want := []byte{0, 0, 0, 2, 0, 0, 0, 2,
		255, 255, 8, 100, 0, 0, 0, 0,
		255, 255, 8, 100, 0, 0, 0, 0}
	if !bytes.Equal(out, want) {
		t.Fatalf("got %v\nwant %v", out, want)
	}
	if iconARGB([]byte("not a png"), 2) != nil {
		t.Fatal("garbage decoded")
	}
}
