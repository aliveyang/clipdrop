package tray

import (
	"bytes"
	"image/png"
	"testing"
)

func TestTemplateIconPNGBytes(t *testing.T) {
	for _, status := range []string{"online", "offline", "connecting", "dnd", "locked"} {
		data := templateIconPNGBytes(status)
		if len(data) == 0 {
			t.Fatalf("status=%s produced empty PNG", status)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("status=%s invalid PNG: %v", status, err)
		}
		b := img.Bounds()
		if b.Dx() != 36 || b.Dy() != 36 {
			t.Fatalf("status=%s expected 36x36 (@2x 18pt), got %dx%d", status, b.Dx(), b.Dy())
		}
		nonTransparent := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl, a := img.At(x, y).RGBA()
				if a > 0 {
					nonTransparent++
					if r != 0 || g != 0 || bl != 0 {
						t.Fatalf("status=%s template pixel (%d,%d) must be pure black+alpha, got rgb=(%d,%d,%d)", status, x, y, r, g, bl)
					}
				}
			}
		}
		if nonTransparent == 0 {
			t.Fatalf("status=%s icon has no opaque pixels", status)
		}
	}
}

func TestRenderIconRGBA(t *testing.T) {
	for _, status := range []string{"online", "offline", "connecting", "dnd", "locked"} {
		data := iconPNGBytes(status)
		if len(data) == 0 {
			t.Fatalf("status=%s produced empty PNG", status)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("status=%s invalid PNG: %v", status, err)
		}
		b := img.Bounds()
		if b.Dx() != 32 || b.Dy() != 32 {
			t.Fatalf("status=%s expected 32x32 tray icon, got %dx%d", status, b.Dx(), b.Dy())
		}
		argb := iconARGB32NetworkOrder(status)
		if len(argb) != 32*32*4 {
			t.Fatalf("status=%s expected 4096 ARGB bytes, got %d", status, len(argb))
		}
	}
}
