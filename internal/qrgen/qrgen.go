package qrgen

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"strings"
	"sync"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed preset_dedproxy.png
var dedproxyPresetPNG []byte

var (
	presetCacheMu sync.RWMutex
	presetCache   = map[string]*image.RGBA{}
)

func getPresetBackgroundCached(tpl string) *image.RGBA {
	key := strings.ToLower(strings.TrimSpace(tpl))
	presetCacheMu.RLock()
	if img, ok := presetCache[key]; ok {
		presetCacheMu.RUnlock()
		return img
	}
	presetCacheMu.RUnlock()

	rendered := renderPresetBackground(key)
	presetCacheMu.Lock()
	presetCache[key] = rendered
	presetCacheMu.Unlock()
	return rendered
}

type Options struct {
	BgPath   string // optional path to uploaded background image (PNG/JPEG)
	Template string // "" | "custom" | "cyber_dark" | "midnight_gold" | "emerald_mesh" | "royal_purple" | "crimson_neon" | "ocean_wave" | "sunset_glow" | "clean_light"
	Position string // "center" | "top" | "bottom"
	SizePct  int    // 30..82 (% of min(bgWidth, bgHeight))
	Padding  int    // white frame padding around QR (px)
}

func IsPresetTemplate(tpl string) bool {
	switch strings.ToLower(strings.TrimSpace(tpl)) {
	case "dedproxy", "cyber_dark", "midnight_gold", "emerald_mesh", "royal_purple", "crimson_neon", "ocean_wave", "sunset_glow", "clean_light":
		return true
	}
	return false
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func blendPixel(dst *image.RGBA, x, y int, col color.RGBA) {
	b := dst.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y || col.A == 0 {
		return
	}
	a := float64(col.A) / 255.0
	c := dst.RGBAAt(x, y)
	dst.SetRGBA(x, y, color.RGBA{
		R: uint8(float64(c.R)*(1-a) + float64(col.R)*a),
		G: uint8(float64(c.G)*(1-a) + float64(col.G)*a),
		B: uint8(float64(c.B)*(1-a) + float64(col.B)*a),
		A: 255,
	})
}

func fillRoundedRect(dst *image.RGBA, rect image.Rectangle, radius int, col color.RGBA) {
	if radius < 0 {
		radius = 0
	}
	w, h := rect.Dx(), rect.Dy()
	if radius*2 > w {
		radius = w / 2
	}
	if radius*2 > h {
		radius = h / 2
	}
	r2 := radius * radius
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			inside := true
			if x < rect.Min.X+radius && y < rect.Min.Y+radius {
				dx := (rect.Min.X + radius) - x
				dy := (rect.Min.Y + radius) - y
				inside = dx*dx+dy*dy <= r2
			} else if x >= rect.Max.X-radius && y < rect.Min.Y+radius {
				dx := x - (rect.Max.X - radius - 1)
				dy := (rect.Min.Y + radius) - y
				inside = dx*dx+dy*dy <= r2
			} else if x < rect.Min.X+radius && y >= rect.Max.Y-radius {
				dx := (rect.Min.X + radius) - x
				dy := y - (rect.Max.Y - radius - 1)
				inside = dx*dx+dy*dy <= r2
			} else if x >= rect.Max.X-radius && y >= rect.Max.Y-radius {
				dx := x - (rect.Max.X - radius - 1)
				dy := y - (rect.Max.Y - radius - 1)
				inside = dx*dx+dy*dy <= r2
			}
			if inside {
				if col.A == 255 {
					dst.SetRGBA(x, y, col)
				} else {
					blendPixel(dst, x, y, col)
				}
			}
		}
	}
}

func drawCornerBrackets(dst *image.RGBA, w, h, pad, length, thick int, col color.RGBA) {
	fill := func(x0, y0, x1, y1 int) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				blendPixel(dst, x, y, col)
			}
		}
	}
	fill(pad, pad, pad+length, pad+thick)
	fill(pad, pad, pad+thick, pad+length)
	fill(w-pad-length, pad, w-pad, pad+thick)
	fill(w-pad-thick, pad, w-pad, pad+length)
	fill(pad, h-pad-thick, pad+length, h-pad)
	fill(pad, h-pad-length, pad+thick, h-pad)
	fill(w-pad-length, h-pad-thick, w-pad, h-pad)
	fill(w-pad-thick, h-pad-length, w-pad, h-pad)
}

func drawBorderRect(dst *image.RGBA, w, h, pad, thick int, col color.RGBA) {
	for t := 0; t < thick; t++ {
		for x := pad; x < w-pad; x++ {
			blendPixel(dst, x, pad+t, col)
			blendPixel(dst, x, h-pad-1-t, col)
		}
		for y := pad; y < h-pad; y++ {
			blendPixel(dst, pad+t, y, col)
			blendPixel(dst, w-pad-1-t, y, col)
		}
	}
}

func drawConcentricRings(dst *image.RGBA, w, h int, col color.RGBA) {
	cx, cy := float64(w)/2, float64(h)/2
	radii := []float64{255, 310, 365}
	for y := 0; y < h; y++ {
		dy := float64(y) - cy
		for x := 0; x < w; x++ {
			dx := float64(x) - cx
			d := math.Sqrt(dx*dx + dy*dy)
			for _, r := range radii {
				if math.Abs(d-r) < 1.1 {
					blendPixel(dst, x, y, col)
					break
				}
			}
		}
	}
}

func drawWaveLines(dst *image.RGBA, w, h int, col color.RGBA) {
	for k := 0; k < 6; k++ {
		baseY := 90.0 + float64(k)*110.0
		amp := 22.0 + float64(k%3)*8.0
		freq := 0.011 + float64(k%2)*0.004
		phase := float64(k) * 0.9
		for x := 0; x < w; x++ {
			y := int(baseY + math.Sin(float64(x)*freq+phase)*amp)
			blendPixel(dst, x, y, col)
			blendPixel(dst, x, y+1, col)
		}
	}
}

func renderPresetBackground(tpl string) *image.RGBA {
	if strings.ToLower(strings.TrimSpace(tpl)) == "dedproxy" && len(dedproxyPresetPNG) > 0 {
		if dec, _, err := image.Decode(bytes.NewReader(dedproxyPresetPNG)); err == nil {
			b := dec.Bounds()
			rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
			draw.Draw(rgba, rgba.Bounds(), dec, b.Min, draw.Src)
			return rgba
		}
	}
	const w, h = 720, 720
	dst := image.NewRGBA(image.Rect(0, 0, w, h))

	type pal struct {
		baseR, baseG, baseB int
		gradR, gradG, gradB int
		g1R, g1G, g1B       int
		g2R, g2G, g2B       int
		pattern             string // "grid" | "rings" | "waves" | "diag"
		patCol, bracketCol  color.RGBA
	}
	var p pal
	switch strings.ToLower(strings.TrimSpace(tpl)) {
	case "midnight_gold":
		p = pal{10, 10, 14, 10, 8, 10, 225, 165, 38, 155, 85, 22, "rings", color.RGBA{250, 204, 21, 34}, color.RGBA{250, 204, 21, 230}}
	case "emerald_mesh":
		p = pal{5, 16, 18, 6, 18, 18, 16, 185, 129, 14, 125, 160, "grid", color.RGBA{52, 211, 153, 22}, color.RGBA{52, 211, 153, 225}}
	case "royal_purple":
		p = pal{14, 8, 28, 18, 8, 30, 168, 85, 247, 236, 72, 153, "rings", color.RGBA{216, 180, 254, 34}, color.RGBA{192, 132, 252, 230}}
	case "crimson_neon":
		p = pal{16, 8, 12, 12, 6, 10, 244, 63, 94, 249, 115, 22, "diag", color.RGBA{251, 113, 133, 24}, color.RGBA{244, 63, 94, 235}}
	case "ocean_wave":
		p = pal{6, 18, 36, 4, 22, 34, 14, 165, 233, 56, 189, 248, "waves", color.RGBA{125, 211, 252, 34}, color.RGBA{56, 189, 248, 230}}
	case "sunset_glow":
		p = pal{26, 12, 28, 18, 10, 16, 251, 146, 60, 236, 72, 153, "waves", color.RGBA{253, 186, 116, 32}, color.RGBA{251, 146, 60, 230}}
	case "clean_light":
		p = pal{238, 244, 252, -10, -8, -4, -22, -6, 8, -14, -14, 10, "grid", color.RGBA{15, 23, 42, 14}, color.RGBA{2, 132, 199, 215}}
	default: // cyber_dark
		p = pal{8, 13, 28, 8, 10, 22, 14, 118, 170, 72, 48, 155, "grid", color.RGBA{148, 163, 184, 18}, color.RGBA{56, 189, 248, 225}}
	}

	fw, fh := float64(w), float64(h)
	for y := 0; y < h; y++ {
		t := float64(y) / fh
		for x := 0; x < w; x++ {
			r := p.baseR + int(float64(p.gradR)*t)
			g := p.baseG + int(float64(p.gradG)*t)
			b := p.baseB + int(float64(p.gradB)*t)
			dx1, dy1 := (float64(x)-fw*0.82)/(fw*0.58), (float64(y)-fh*0.16)/(fh*0.58)
			if d1 := 1.0 - math.Sqrt(dx1*dx1+dy1*dy1); d1 > 0 {
				d1 *= d1
				r += int(float64(p.g1R) * d1)
				g += int(float64(p.g1G) * d1)
				b += int(float64(p.g1B) * d1)
			}
			dx2, dy2 := (float64(x)-fw*0.18)/(fw*0.60), (float64(y)-fh*0.84)/(fh*0.60)
			if d2 := 1.0 - math.Sqrt(dx2*dx2+dy2*dy2); d2 > 0 {
				d2 *= d2
				r += int(float64(p.g2R) * d2)
				g += int(float64(p.g2G) * d2)
				b += int(float64(p.g2B) * d2)
			}
			dst.SetRGBA(x, y, color.RGBA{clampByte(r), clampByte(g), clampByte(b), 255})
		}
	}

	switch p.pattern {
	case "rings":
		drawConcentricRings(dst, w, h, p.patCol)
	case "waves":
		drawWaveLines(dst, w, h, p.patCol)
	case "diag":
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				if (x+y)%38 == 0 {
					blendPixel(dst, x, y, p.patCol)
				}
			}
		}
	default: // grid
		for x := 0; x < w; x += 36 {
			for y := 0; y < h; y++ {
				blendPixel(dst, x, y, p.patCol)
			}
		}
		for y := 0; y < h; y += 36 {
			for x := 0; x < w; x++ {
				blendPixel(dst, x, y, p.patCol)
			}
		}
	}

	drawBorderRect(dst, w, h, 26, 2, color.RGBA{p.bracketCol.R, p.bracketCol.G, p.bracketCol.B, 68})
	drawCornerBrackets(dst, w, h, 46, 52, 4, p.bracketCol)
	return dst
}

func resizeBilinear(src image.Image, newW, newH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	if sw <= 1 || sh <= 1 || newW <= 1 || newH <= 1 {
		for y := 0; y < newH; y++ {
			for x := 0; x < newW; x++ {
				dst.Set(x, y, src.At(sb.Min.X+(x*sw)/newW, sb.Min.Y+(y*sh)/newH))
			}
		}
		return dst
	}
	xRatio := float64(sw-1) / float64(newW-1)
	yRatio := float64(sh-1) / float64(newH-1)
	for y := 0; y < newH; y++ {
		gy := float64(y) * yRatio
		y0 := int(gy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := gy - float64(y0)
		for x := 0; x < newW; x++ {
			gx := float64(x) * xRatio
			x0 := int(gx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := gx - float64(x0)
			r00, g00, b00, a00 := src.At(sb.Min.X+x0, sb.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(sb.Min.X+x1, sb.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(sb.Min.X+x0, sb.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(sb.Min.X+x1, sb.Min.Y+y1).RGBA()
			lerp := func(c00, c10, c01, c11 uint32) uint8 {
				top := float64(c00)*(1-wx) + float64(c10)*wx
				bot := float64(c01)*(1-wx) + float64(c11)*wx
				return uint8((top*(1-wy) + bot*wy) / 257.0)
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: lerp(r00, r10, r01, r11),
				G: lerp(g00, g10, g01, g11),
				B: lerp(b00, b10, b01, b11),
				A: lerp(a00, a10, a01, a11),
			})
		}
	}
	return dst
}

func GeneratePNG(content string, opt Options) ([]byte, error) {
	var bgImg image.Image
	tpl := strings.ToLower(strings.TrimSpace(opt.Template))
	if (tpl == "" || tpl == "custom") && strings.TrimSpace(opt.BgPath) != "" {
		const maxBgBytes = 12 << 20
		if fi, serr := os.Stat(opt.BgPath); serr == nil && fi.Size() >= 32 && fi.Size() <= maxBgBytes {
			if rawBg, err := os.ReadFile(opt.BgPath); err == nil && len(rawBg) >= 32 {
				const maxPixels = 25_000_000
				if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(rawBg)); cerr == nil && cfg.Width > 0 && cfg.Height > 0 && int64(cfg.Width)*int64(cfg.Height) <= maxPixels {
					if dec, _, derr := image.Decode(bytes.NewReader(rawBg)); derr == nil {
						bgImg = dec
					}
				}
			}
		}
	}
	if bgImg == nil && IsPresetTemplate(tpl) {
		bgImg = getPresetBackgroundCached(tpl)
	}
	if bgImg == nil {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}

	b := bgImg.Bounds()
	bw, bh := b.Dx(), b.Dy()
	if bw <= 0 || bh <= 0 {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}
	if bw > 1080 || bh > 1080 {
		if bw >= bh {
			bh = (bh * 1080) / bw
			bw = 1080
		} else {
			bw = (bw * 1080) / bh
			bh = 1080
		}
		if bw < 1 {
			bw = 1
		}
		if bh < 1 {
			bh = 1
		}
		bgImg = resizeBilinear(bgImg, bw, bh)
		b = bgImg.Bounds()
	}

	canvas := image.NewRGBA(image.Rect(0, 0, bw, bh))
	draw.Draw(canvas, canvas.Bounds(), bgImg, b.Min, draw.Src)

	// Dedicated frame-aligned QR placement for the "dedproxy" branded card preset
	if tpl == "dedproxy" {
		// White box inside 960x980 template is (112, 256) -> 736x640 (square QR centered horizontally & vertically)
		boxX := (bw * 112) / 960
		boxY := (bh * 256) / 980
		boxW := (bw * 736) / 960
		boxS := (bh * 640) / 980
		pct := opt.SizePct
		if pct < 30 || pct > 82 {
			pct = 56
		}
		// Map SizePct (30..82) cleanly to 66%..90% of the inner box height so QR never clips the blue border
		innerPct := 66 + ((pct - 30) * 24) / 52
		qrSize := (boxS * innerPct) / 100
		if qrSize < 180 {
			qrSize = 180
		}
		if qrSize > boxS-36 {
			qrSize = boxS - 36
		}
		q, err := qrcode.New(content, qrcode.Medium)
		if err != nil {
			return nil, err
		}
		q.DisableBorder = true
		qrImg := q.Image(qrSize)
		qx := boxX + (boxW-qrSize)/2
		qy := boxY + (boxS-qrSize)/2
		draw.Draw(canvas, image.Rect(qx, qy, qx+qrSize, qy+qrSize), qrImg, qrImg.Bounds().Min, draw.Over)
		var out bytes.Buffer
		if err := png.Encode(&out, canvas); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}

	pct := opt.SizePct
	if pct < 30 || pct > 82 {
		pct = 56
	}
	minSide := bw
	if bh < minSide {
		minSide = bh
	}
	qrSize := (minSide * pct) / 100
	if qrSize < 160 {
		qrSize = 160
	}
	if qrSize > minSide-24 {
		qrSize = minSide - 24
	}
	if qrSize < 100 {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}

	q, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	q.DisableBorder = true
	qrImg := q.Image(qrSize)

	pad := opt.Padding
	if pad < 8 || pad > 44 {
		pad = 18
	}
	cardW, cardH := qrSize+pad*2, qrSize+pad*2
	if cardW > bw-8 {
		cardW = bw - 8
	}
	if cardH > bh-8 {
		cardH = bh - 8
	}

	cx, cy := (bw-cardW)/2, (bh-cardH)/2
	switch strings.ToLower(strings.TrimSpace(opt.Position)) {
	case "top":
		cy = bh / 10
	case "bottom":
		cy = bh - cardH - bh/10
	}
	if cy+cardH > bh-6 {
		cy = bh - cardH - 6
	}
	if cy < 6 {
		cy = 6
	}

	// Soft drop shadow + white rounded card
	fillRoundedRect(canvas, image.Rect(cx-6, cy-4, cx+cardW+6, cy+cardH+8), 24, color.RGBA{5, 10, 22, 130})
	fillRoundedRect(canvas, image.Rect(cx, cy, cx+cardW, cy+cardH), 18, color.RGBA{255, 255, 255, 255})
	draw.Draw(canvas, image.Rect(cx+(cardW-qrSize)/2, cy+(cardH-qrSize)/2, cx+(cardW+qrSize)/2, cy+(cardH+qrSize)/2), qrImg, qrImg.Bounds().Min, draw.Over)

	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
