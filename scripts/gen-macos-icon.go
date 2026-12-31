//go:build ignore

// gen-macos-icon renders a 1024x1024 Apple-HIG-compliant macOS app icon PNG
// (continuous superellipse squircle with ~10% outer margin, sky-blue gradient,
// subtle highlight/shadow, and crisp SF-Symbols-style drop-into-tray glyph).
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

// insideSquircle checks membership in Apple-like superellipse centered at (cx, cy)
// with half-size r and exponent n (~5.0 matches macOS Big Sur–Sequoia squircle curvature).
func insideSquircle(x, y, cx, cy, r, n float64) bool {
	dx := math.Abs(x-cx) / r
	dy := math.Abs(y-cy) / r
	if dx > 1 || dy > 1 {
		return false
	}
	return math.Pow(dx, n)+math.Pow(dy, n) <= 1.0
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

// distToArc returns Euclidean distance from (px, py) to the circular arc centered at (cx, cy)
// with radius R spanning angles [a0, a1] radians.
func distToArc(px, py, cx, cy, R, a0, a1 float64) float64 {
	ang := math.Atan2(py-cy, px-cx)
	if ang < 0 {
		ang += 2 * math.Pi
	}
	if ang >= a0 && ang <= a1 {
		return math.Abs(math.Hypot(px-cx, py-cy) - R)
	}
	d0 := math.Hypot(px-(cx+R*math.Cos(a0)), py-(cy+R*math.Sin(a0)))
	d1 := math.Hypot(px-(cx+R*math.Cos(a1)), py-(cy+R*math.Sin(a1)))
	if d0 < d1 {
		return d0
	}
	return d1
}

func insideGlyph(x, y float64) bool {
	const strokeR = 34.0

	// 1. Vertical arrow shaft with symmetrical rounded caps
	if distToSegment(x, y, 512, 260, 512, 566) <= strokeR {
		return true
	}
	// 2. Crisp V-chevron downward arrowhead with rounded tips
	if distToSegment(x, y, 368, 444, 512, 588) <= strokeR {
		return true
	}
	if distToSegment(x, y, 656, 444, 512, 588) <= strokeR {
		return true
	}
	// 3. Symmetrical SF-Symbols-style U-shaped receiver tray:
	//    left vertical arm -> smooth bottom-left quarter-circle elbow ->
	//    horizontal bottom bar -> smooth bottom-right elbow -> right vertical arm.
	//    All ends have uniform strokeR (34px) rounded caps with zero sharp corners.
	const (
		leftX   = 298.0
		rightX  = 726.0
		topY    = 588.0
		botY    = 726.0
		elbowR  = 56.0
	)
	if distToSegment(x, y, leftX, topY, leftX, botY-elbowR) <= strokeR {
		return true
	}
	if distToSegment(x, y, rightX, topY, rightX, botY-elbowR) <= strokeR {
		return true
	}
	if distToSegment(x, y, leftX+elbowR, botY, rightX-elbowR, botY) <= strokeR {
		return true
	}
	// Bottom-left arc: center (leftX+elbowR, botY-elbowR), angles [pi/2, pi]
	if distToArc(x, y, leftX+elbowR, botY-elbowR, elbowR, 0.5*math.Pi, math.Pi) <= strokeR {
		return true
	}
	// Bottom-right arc: center (rightX-elbowR, botY-elbowR), angles [0, pi/2]
	if distToArc(x, y, rightX-elbowR, botY-elbowR, elbowR, 0, 0.5*math.Pi) <= strokeR {
		return true
	}
	return false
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
		sa := clamp01((1.0-d)*1.8) * 0.22
		return 0, 0, 0, sa
	}

	if !insideSquircle(x, y, cx, cy, radius, exp) {
		return 0, 0, 0, 0
	}

	// Vertical sky-blue gradient (#38bdf8 top -> #0284c7 bottom)
	t := clamp01((y - (cy - radius)) / (2 * radius))
	br := lerp(56, 2, t) / 255.0
	bg := lerp(189, 132, t) / 255.0
	bb := lerp(248, 199, t) / 255.0

	// Subtle top inner glass highlight
	if t < 0.35 {
		hl := (1.0 - t/0.35) * 0.12
		br = clamp01(br + hl)
		bg = clamp01(bg + hl)
		bb = clamp01(bb + hl)
	}

	// Subtle glyph drop shadow for depth
	if insideGlyph(x, y-14) && !insideGlyph(x, y) {
		br *= 0.80
		bg *= 0.80
		bb *= 0.80
	}

	// Crisp pure white foreground glyph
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
