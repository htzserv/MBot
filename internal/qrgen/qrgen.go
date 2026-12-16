package qrgen

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"os"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

type Options struct {
	BgPath    string // optional path to uploaded background image (PNG/JPEG)
	Position  string // "center" | "top" | "bottom"
	SizePct   int    // 35..80 (% of min(bgWidth, bgHeight))
	Padding   int    // white frame padding around QR (px)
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
				dst.SetRGBA(x, y, col)
			}
		}
	}
}

func resizeNearest(src image.Image, newW, newH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	for y := 0; y < newH; y++ {
		sy := sb.Min.Y + (y*sh)/newH
		for x := 0; x < newW; x++ {
			sx := sb.Min.X + (x*sw)/newW
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// GeneratePNG creates a crisp QR code PNG; if BgPath is set and readable, composites the QR
// inside a rounded white card onto the custom background image.
func GeneratePNG(content string, opt Options) ([]byte, error) {
	if strings.TrimSpace(opt.BgPath) == "" {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}
	rawBg, err := os.ReadFile(opt.BgPath)
	if err != nil || len(rawBg) < 32 {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}
	bgImg, _, err := image.Decode(bytes.NewReader(rawBg))
	if err != nil {
		return qrcode.Encode(content, qrcode.Medium, 380)
	}

	b := bgImg.Bounds()
	bw, bh := b.Dx(), b.Dy()
	// Clamp huge backgrounds to max 1080px on longest side so Telegram sendPhoto is instant
	maxDim := 1080
	if bw > maxDim || bh > maxDim {
		if bw >= bh {
			bh = (bh * maxDim) / bw
			bw = maxDim
		} else {
			bw = (bw * maxDim) / bh
			bh = maxDim
		}
		bgImg = resizeNearest(bgImg, bw, bh)
		b = bgImg.Bounds()
	}

	canvas := image.NewRGBA(image.Rect(0, 0, bw, bh))
	draw.Draw(canvas, canvas.Bounds(), bgImg, b.Min, draw.Src)

	pct := opt.SizePct
	if pct < 30 || pct > 82 {
		pct = 54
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
	cardW := qrSize + pad*2
	cardH := qrSize + pad*2
	if cardW > bw-8 {
		cardW = bw - 8
	}
	if cardH > bh-8 {
		cardH = bh - 8
	}

	cx := (bw - cardW) / 2
	cy := (bh - cardH) / 2
	switch strings.ToLower(strings.TrimSpace(opt.Position)) {
	case "top":
		cy = bh / 10
		if cy < 12 {
			cy = 12
		}
	case "bottom":
		cy = bh - cardH - bh/10
		if cy < 12 {
			cy = 12
		}
	}
	if cy+cardH > bh-6 {
		cy = bh - cardH - 6
	}
	if cy < 6 {
		cy = 6
	}

	// Subtle dark border + crisp white rounded card so QR always scans on any dark/colorful background
	outerRect := image.Rect(cx-3, cy-3, cx+cardW+3, cy+cardH+3)
	fillRoundedRect(canvas, outerRect, 22, color.RGBA{R: 15, G: 23, B: 42, A: 185})
	cardRect := image.Rect(cx, cy, cx+cardW, cy+cardH)
	fillRoundedRect(canvas, cardRect, 18, color.RGBA{R: 255, G: 255, B: 255, A: 255})

	qrDest := image.Rect(cx+(cardW-qrSize)/2, cy+(cardH-qrSize)/2, cx+(cardW+qrSize)/2, cy+(cardH+qrSize)/2)
	draw.Draw(canvas, qrDest, qrImg, qrImg.Bounds().Min, draw.Over)

	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
