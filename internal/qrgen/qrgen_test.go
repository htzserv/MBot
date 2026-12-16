package qrgen

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratePNGWithAndWithoutBg(t *testing.T) {
	plain, err := GeneratePNG("https://sub.example.com/sub/abc123", Options{})
	if err != nil || len(plain) < 100 {
		t.Fatalf("plain QR failed: err=%v len=%d", err, len(plain))
	}

	dir := t.TempDir()
	bgPath := filepath.Join(dir, "bg.png")
	bg := image.NewRGBA(image.Rect(0, 0, 600, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 600; x++ {
			bg.SetRGBA(x, y, color.RGBA{R: 15, G: 23, B: 42, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, bg)
	if err := os.WriteFile(bgPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	branded, err := GeneratePNG("https://sub.example.com/sub/abc123", Options{
		BgPath:   bgPath,
		Position: "center",
		SizePct:  56,
		Padding:  18,
	})
	if err != nil || len(branded) < 500 {
		t.Fatalf("branded QR failed: err=%v len=%d", err, len(branded))
	}
	img, err := png.Decode(bytes.NewReader(branded))
	if err != nil || img.Bounds().Dx() != 600 || img.Bounds().Dy() != 600 {
		t.Fatalf("unexpected composited dimensions: err=%v bounds=%v", err, img.Bounds())
	}
}
