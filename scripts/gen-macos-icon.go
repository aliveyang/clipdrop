//go:build ignore

// gen-macos-icon renders a 1024x1024 Apple-HIG-compliant macOS app icon PNG
// (continuous superellipse squircle with ~10% outer margin, azure-sky gradient,
// subtle depth, and ClipDrop's minimalist clipboard + drop-arrow mark).
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

const (
	canvasSize = 1024
	ss         = 4 // 4x4 supersampling for crisp anti-aliased curves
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

// insideSquircle checks membership in an Apple-like superellipse centered at (cx, cy)
// with half-size r and exponent n (~5.0 matches macOS squircle curvature).
func insideSquircle(x, y, cx, cy, r, n float64) bool {
	dx := math.Abs(x-cx) / r
	dy := math.Abs(y-cy) / r
	if dx > 1 || dy > 1 {
		return false
	}
	return math.Pow(dx, n)+math.Pow(dy, n) <= 1.0
}

// sdRoundedBox returns the signed distance from (px, py) to an axis-aligned
// rounded rectangle centered at (cx, cy) with half-extents (hx, hy) and corner radius r.
func sdRoundedBox(px, py, cx, cy, hx, hy, r float64) float64 {
	qx := math.Abs(px-cx) - (hx - r)
	qy := math.Abs(py-cy) - (hy - r)
	outX := math.Max(qx, 0)
	outY := math.Max(qy, 0)
	outside := math.Hypot(outX, outY)
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - r
}

// distToSegment returns Euclidean distance from point (px, py) to segment (ax, ay)-(bx, by).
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

// insideDropArrow returns true if (x, y) is inside the negative-space downward drop arrow.
func insideDropArrow(x, y float64) bool {
	const strokeR = 36.0
	// Vertical shaft
	if distToSegment(x, y, 512, 422, 512, 650) <= strokeR {
		return true
	}
	// Crisp 90-degree downward V-chevron
	if distToSegment(x, y, 398, 548, 512, 662) <= strokeR {
		return true
	}
	if distToSegment(x, y, 626, 548, 512, 662) <= strokeR {
		return true
	}
	return false
}

// insideGlyph evaluates ClipDrop's unified mark:
// a crisp rounded clipboard with a recessed top binder clip pill and a
// bold negative-space downward drop arrow punched through the center.
func insideGlyph(x, y float64) bool {
	// 1. Top binder clip pill (centered at x=512, y=260, size 204x72, full stadium radius 36)
	if sdRoundedBox(x, y, 512, 260, 102, 36, 36) <= 0 {
		return true
	}

	// 2. Main clipboard body (centered at x=512, y=534, size 444x508, radius 76)
	if sdRoundedBox(x, y, 512, 534, 222, 254, 76) > 0 {
		return false
	}

	// 3. Recessed cradle cutout separating the top clip pill cleanly from the board
	if sdRoundedBox(x, y, 512, 272, 134, 62, 60) <= 0 {
		return false
	}

	// 4. Negative-space downward drop arrow in the optical center of the board
	if insideDropArrow(x, y) {
		return false
	}

	return true
}

func sample(x, y float64) (r, g, b, a float64) {
	const (
		cx     = 512.0
		cy     = 512.0
		radius = 412.0 // 824x824 body inside 1024x1024 canvas (~10% macOS HIG margin)
		exp    = 5.0
	)

	// Soft outer drop shadow underneath squircle
	if insideSquircle(x, y-16, cx, cy, radius+18, exp) && !insideSquircle(x, y, cx, cy, radius, exp) {
		dx := math.Abs(x-cx) / (radius + 18)
		dy := math.Abs(y-16-cy) / (radius + 18)
		d := math.Pow(dx, exp) + math.Pow(dy, exp)
		sa := clamp01((1.0-d)*1.8) * 0.20
		return 0, 0, 0, sa
	}

	if !insideSquircle(x, y, cx, cy, radius, exp) {
		return 0, 0, 0, 0
	}

	// Clean diagonal azure gradient (#38bdf8 top-left -> #0ea5e9 mid -> #2563eb bottom-right)
	t := clamp01(((x - (cx - radius)) * 0.35 + (y - (cy - radius)) * 0.65) / (2 * radius))
	var br, bg, bb float64
	if t < 0.5 {
		u := t * 2.0
		br = lerp(56, 14, u) / 255.0
		bg = lerp(189, 165, u) / 255.0
		bb = lerp(248, 233, u) / 255.0
	} else {
		u := (t - 0.5) * 2.0
		br = lerp(14, 37, u) / 255.0
		bg = lerp(165, 99, u) / 255.0
		bb = lerp(233, 235, u) / 255.0
	}

	// Restrained top inner glass sheen
	vy := clamp01((y - (cy - radius)) / (2 * radius))
	if vy < 0.32 {
		hl := (1.0 - vy/0.32) * 0.10
		br = clamp01(br + hl)
		bg = clamp01(bg + hl)
		bb = clamp01(bb + hl)
	}

	// Subtle elevation shadow beneath the clipboard mark
	if insideGlyph(x, y-12) && !insideGlyph(x, y) {
		br *= 0.84
		bg *= 0.84
		bb *= 0.84
	}

	// Pure white foreground mark
	if insideGlyph(x, y) {
		return 1.0, 1.0, 1.0, 1.0
	}

	return br, bg, bb, 1.0
}

func main() {
	outPath := flag.String("out", "AppIcon-1024.png", "output PNG path")
	flag.Parse()

	img := image.NewNRGBA(image.Rect(0, 0, canvasSize, canvasSize))
	inv := 1.0 / float64(ss*ss)

	for py := 0; py < canvasSize; py++ {
		for px := 0; px < canvasSize; px++ {
			var ar, ag, ab, aa float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					fx := float64(px) + (float64(sx)+0.5)/float64(ss)
					fy := float64(py) + (float64(sy)+0.5)/float64(ss)
					r, g, b, a := sample(fx, fy)
					ar += r * a
					ag += g * a
					ab += b * a
					aa += a
				}
			}
			aa *= inv
			if aa <= 0.0001 {
				continue
			}
			ar = clamp01((ar * inv) / aa)
			ag = clamp01((ag * inv) / aa)
			ab = clamp01((ab * inv) / aa)
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(math.Round(ar * 255)),
				G: uint8(math.Round(ag * 255)),
				B: uint8(math.Round(ab * 255)),
				A: uint8(math.Round(clamp01(aa) * 255)),
			})
		}
	}

	f, err := os.Create(*outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create %s: %v\n", *outPath, err)
		os.Exit(1)
	}
	defer f.Close()

	if err := png.Encode(f, img); err != nil {
		fmt.Fprintf(os.Stderr, "encode PNG: %v\n", err)
		os.Exit(1)
	}
}
