package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func sdRoundedBox(px, py, cx, cy, hx, hy, r float64) float64 {
	qx := math.Abs(px-cx) - (hx - r)
	qy := math.Abs(py-cy) - (hy - r)
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - r
}

func distToSegment(px, py, ax, ay, bx, by float64) float64 {
	vx, vy := bx-ax, by-ay
	wx, wy := px-ax, py-ay
	c1 := wx*vx + wy*vy
	if c1 <= 0 {
		return math.Hypot(px-ax, py-ay)
	}
	c2 := vx*vx + vy*vy
	if c2 <= c1 {
		return math.Hypot(px-bx, py-by)
	}
	t := c1 / c2
	return math.Hypot(px-(ax+t*vx), py-(ay+t*vy))
}

// insideClipboardMark evaluates ClipDrop's minimalist clipboard + drop-arrow silhouette
// in normalized coordinates u, v in [0, 1], optically tuned for small tray/menu bar sizes.
func insideClipboardMark(u, v float64) bool {
	// Top binder clip pill
	if sdRoundedBox(u, v, 0.50, 0.165, 0.155, 0.056, 0.056) <= 0 {
		return true
	}

	// Main rounded clipboard body
	if sdRoundedBox(u, v, 0.50, 0.555, 0.325, 0.365, 0.11) > 0 {
		return false
	}

	// Clean negative-space cradle separating top clip pill from board
	if sdRoundedBox(u, v, 0.50, 0.185, 0.205, 0.098, 0.092) <= 0 {
		return false
	}

	// Bold negative-space downward drop arrow centered optically inside the board
	const r = 0.056
	if distToSegment(u, v, 0.50, 0.40, 0.50, 0.72) <= r {
		return false
	}
	if distToSegment(u, v, 0.335, 0.575, 0.50, 0.74) <= r {
		return false
	}
	if distToSegment(u, v, 0.665, 0.575, 0.50, 0.74) <= r {
		return false
	}

	return true
}

// renderIconRGBA creates a crisp 32x32 4x4-supersampled rounded-square badge
// with ClipDrop's white clipboard + drop-arrow mark (Windows / Linux tray).
func renderIconRGBA(status string) *image.RGBA {
	const (
		size = 32
		ss   = 4
	)
	img := image.NewRGBA(image.Rect(0, 0, size, size))

	// Top-to-bottom status gradient colors
	topR, topG, topB := 56.0, 189.0, 248.0  // sky-400
	botR, botG, botB := 37.0, 99.0, 235.0   // blue-600
	switch status {
	case "offline", "connecting":
		topR, topG, topB = 148, 163, 184 // slate-400
		botR, botG, botB = 71, 85, 105   // slate-600
	case "locked":
		topR, topG, topB = 251, 191, 36 // amber-400
		botR, botG, botB = 217, 119, 6  // amber-600
	case "dnd":
		topR, topG, topB = 129, 140, 248 // indigo-400
		botR, botG, botB = 79, 70, 229   // indigo-600
	}

	inv := 1.0 / float64(ss*ss)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var ar, ag, ab, aa float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					fx := float64(px) + (float64(sx)+0.5)/float64(ss)
					fy := float64(py) + (float64(sy)+0.5)/float64(ss)

					// Rounded badge: 30x30 centered at (16, 16), corner radius 7.5
					if sdRoundedBox(fx, fy, 16.0, 16.0, 15.0, 15.0, 7.5) > 0 {
						continue
					}

					// Map badge interior [4.2 .. 27.8] to normalized mark [0 .. 1]
					u := (fx - 4.2) / 23.6
					v := (fy - 4.2) / 23.6
					if insideClipboardMark(u, v) {
						ar += 1.0
						ag += 1.0
						ab += 1.0
						aa += 1.0
						continue
					}

					t := clamp01((fy - 1.0) / 30.0)
					ar += lerp(topR, botR, t) / 255.0
					ag += lerp(topG, botG, t) / 255.0
					ab += lerp(topB, botB, t) / 255.0
					aa += 1.0
				}
			}
			aa *= inv
			if aa <= 0.0001 {
				continue
			}
			// image.RGBA stores premultiplied alpha
			img.SetRGBA(px, py, color.RGBA{
				R: uint8(math.Round(clamp01(ar*inv) * 255)),
				G: uint8(math.Round(clamp01(ag*inv) * 255)),
				B: uint8(math.Round(clamp01(ab*inv) * 255)),
				A: uint8(math.Round(clamp01(aa) * 255)),
			})
		}
	}

	return img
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

// renderTemplateIconRGBA creates a 36x36 (@2x for 18x18pt) 4x4-supersampled monochrome
// pure black+alpha template icon suitable for macOS NSStatusBar (isTemplate = YES).
func renderTemplateIconRGBA(status string) *image.RGBA {
	const (
		size = 36
		ss   = 4
	)
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	inv := 1.0 / float64(ss*ss)

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var aa float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					fx := float64(px) + (float64(sx)+0.5)/float64(ss)
					fy := float64(py) + (float64(sy)+0.5)/float64(ss)

					// Map 30x30 active area [3..33] inside 36x36 canvas to [0..1]
					u := (fx - 3.0) / 30.0
					v := (fy - 3.0) / 30.0
					opaque := insideClipboardMark(u, v)

					// Status badge in top-right corner with clean cutout halo
					switch status {
					case "dnd":
						d := math.Hypot(fx-29.0, fy-7.5)
						if d <= 5.6 {
							opaque = false
						}
						if d <= 3.8 {
							opaque = true
						}
					case "locked":
						// Clean hollow ring indicator with transparent halo
						d := math.Hypot(fx-29.0, fy-7.5)
						if d <= 6.2 {
							opaque = false
						}
						if d <= 4.6 && d >= 2.2 {
							opaque = true
						}
					}

					if opaque {
						aa += 1.0
					}
				}
			}
			a := uint8(math.Round(clamp01(aa*inv) * 255))
			if a > 0 {
				img.SetRGBA(px, py, color.RGBA{R: 0, G: 0, B: 0, A: a})
			}
		}
	}

	return img
}

func templateIconPNGBytes(status string) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, renderTemplateIconRGBA(status))
	return buf.Bytes()
}
