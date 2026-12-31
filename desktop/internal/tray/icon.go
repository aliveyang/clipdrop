package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

// renderIconRGBA creates a crisp 32x32 rounded-square sky-blue badge with a white arrow/drop glyph.
func renderIconRGBA(status string) *image.RGBA {
	const size = 32
	img := image.NewRGBA(image.Rect(0, 0, size, size))

	bg := color.RGBA{R: 14, G: 165, B: 233, A: 255} // sky-500 (online)
	switch status {
	case "offline", "connecting":
		bg = color.RGBA{R: 100, G: 116, B: 139, A: 255} // slate-500
	case "locked":
		bg = color.RGBA{R: 245, G: 158, B: 11, A: 255} // amber-500
	case "dnd":
		bg = color.RGBA{R: 99, G: 102, B: 241, A: 255} // indigo-500
	}

	// Rounded rectangle background (radius = 7)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if insideRoundedRect(x, y, 1, 1, size-2, size-2, 7) {
				img.SetRGBA(x, y, bg)
			}
		}
	}

	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	// Up-down quick-drop chevron + tray bar glyph
	for y := 7; y <= 18; y++ {
		for x := 14; x <= 17; x++ {
			img.SetRGBA(x, y, white)
		}
	}
	// Down arrowhead
	for row := 0; row < 6; row++ {
		y := 15 + row
		for x := 10 + row; x <= 21-row; x++ {
			img.SetRGBA(x, y, white)
		}
	}
	// Bottom receiver bar
	for y := 23; y <= 25; y++ {
		for x := 8; x <= 23; x++ {
			img.SetRGBA(x, y, white)
		}
	}
	return img
}

func insideRoundedRect(x, y, x0, y0, x1, y1, r int) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	dx, dy := 0, 0
	if x < x0+r {
		dx = (x0 + r) - x
	} else if x > x1-r {
		dx = x - (x1 - r)
	}
	if y < y0+r {
		dy = (y0 + r) - y
	} else if y > y1-r {
		dy = y - (y1 - r)
	}
	return dx*dx+dy*dy <= r*r
}

func iconPNGBytes(status string) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, renderIconRGBA(status))
	return buf.Bytes()
}

// iconARGB32NetworkOrder returns 32x32 ARGB32 big-endian bytes required by org.kde.StatusNotifierItem IconPixmap.
func iconARGB32NetworkOrder(status string) []byte {
	img := renderIconRGBA(status)
	out := make([]byte, 32*32*4)
	idx := 0
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			c := img.RGBAAt(x, y)
			out[idx] = c.A
			out[idx+1] = c.R
			out[idx+2] = c.G
			out[idx+3] = c.B
			idx += 4
		}
	}
	return out
}
