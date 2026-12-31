package main

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	lua "github.com/Shopify/go-lua"
)

func solidImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	return img
}

func callResize(t *testing.T, data []byte, maxW, maxH float64) (string, string, bool) {
	t.Helper()
	l := lua.NewState()
	l.PushString(string(data))
	l.PushNumber(maxW)
	l.PushNumber(maxH)
	if n := imageResize(l); n != 2 {
		t.Fatalf("imageResize returned %d values, want 2", n)
	}
	if l.IsNil(-2) {
		errStr, _ := l.ToString(-1)
		t.Fatalf("imageResize returned nil: %s", errStr)
	}
	out, _ := l.ToString(-2)
	ct, _ := l.ToString(-1)
	return out, ct, true
}

func decodeDims(t *testing.T, data []byte) (int, int, string) {
	t.Helper()
	cfg, format, err := image.DecodeConfig(bytes.NewReader([]byte(data)))
	if err != nil {
		t.Fatalf("decode config: %v", err)
	}
	return cfg.Width, cfg.Height, format
}

func TestImageResizeJPEGScales(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, solidImage(2000, 1000), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	out, ct, _ := callResize(t, buf.Bytes(), 1024, 1024)
	if ct != "image/jpeg" {
		t.Errorf("content_type = %q, want image/jpeg", ct)
	}
	w, h, format := decodeDims(t, []byte(out))
	if format != "jpeg" || w != 1024 || h != 512 {
		t.Errorf("dims = %dx%d (%s), want 1024x512 jpeg", w, h, format)
	}
}

func TestImageResizeNoOpWhenFits(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(400, 300)); err != nil {
		t.Fatal(err)
	}
	out, ct, _ := callResize(t, buf.Bytes(), 1024, 1024)
	if out != buf.String() {
		t.Error("expected original bytes untouched")
	}
	if ct != "image/png" {
		t.Errorf("content_type = %q, want image/png", ct)
	}
}

func TestImageResizePNGScales(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(1600, 1200)); err != nil {
		t.Fatal(err)
	}
	out, ct, _ := callResize(t, buf.Bytes(), 800, 800)
	if ct != "image/png" {
		t.Errorf("content_type = %q, want image/png", ct)
	}
	w, h, _ := decodeDims(t, []byte(out))
	if w != 800 || h != 600 {
		t.Errorf("dims = %dx%d, want 800x600", w, h)
	}
}

func TestImageResizeGIFBecomesPNG(t *testing.T) {
	var buf bytes.Buffer
	if err := gif.Encode(&buf, solidImage(2000, 2000), nil); err != nil {
		t.Fatal(err)
	}
	out, ct, _ := callResize(t, buf.Bytes(), 1024, 1024)
	if ct != "image/png" {
		t.Errorf("content_type = %q, want image/png", ct)
	}
	w, h, format := decodeDims(t, []byte(out))
	if format != "png" || w != 1024 || h != 1024 {
		t.Errorf("dims = %dx%d (%s), want 1024x1024 png", w, h, format)
	}
}

func TestImageResizeRejectsGarbage(t *testing.T) {
	l := lua.NewState()
	l.PushString("not an image")
	l.PushNumber(1024)
	l.PushNumber(1024)
	if n := imageResize(l); n != 2 || !l.IsNil(-2) {
		t.Fatalf("expected nil, err; got %d values", n)
	}
}
