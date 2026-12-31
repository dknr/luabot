package main

import (
	"bytes"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"

	lua "github.com/Shopify/go-lua"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// image.resize(data, max_width, max_height [, quality]) -> data, content_type | nil, err
// Scales data to fit the box preserving aspect ratio, never upscaling.
// When the image already fits, the original bytes are returned untouched.
// Otherwise it is re-encoded in its input format (JPEG, PNG, GIF first
// frame as PNG, WebP as JPEG); quality (1-100, default 85) applies to
// JPEG output only.
func imageResize(l *lua.State) int {
	data, ok := l.ToString(1)
	if !ok {
		lua.Errorf(l, "image.resize expects (data, max_width, max_height [, quality])")
	}
	maxW, _ := l.ToNumber(2)
	maxH, _ := l.ToNumber(3)
	if maxW <= 0 || maxH <= 0 {
		lua.Errorf(l, "image.resize: max_width and max_height must be positive")
	}
	quality := 85
	if q, ok := l.ToNumber(4); ok && q > 0 {
		quality = int(q)
		if quality > 100 {
			quality = 100
		}
	}
	src, format, err := image.Decode(bytes.NewReader([]byte(data)))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if float64(w) <= maxW && float64(h) <= maxH {
		l.PushString(data)
		l.PushString(http.DetectContentType([]byte(data)))
		return 2
	}
	scale := math.Min(maxW/float64(w), maxH/float64(h))
	nw, nh := int(float64(w)*scale), int(float64(h)*scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, bounds, draw.Src, nil)

	var buf bytes.Buffer
	switch format {
	case "jpeg":
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
			l.PushNil()
			l.PushString(err.Error())
			return 2
		}
		l.PushString(buf.String())
		l.PushString("image/jpeg")
	case "gif":
		// GIF decodes to its first frame; PNG keeps the frame as-is.
		fallthrough
	case "png":
		if err := png.Encode(&buf, dst); err != nil {
			l.PushNil()
			l.PushString(err.Error())
			return 2
		}
		l.PushString(buf.String())
		l.PushString("image/png")
	default:
		// WebP and anything else: JPEG (no WebP encoder in x/image).
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
			l.PushNil()
			l.PushString(err.Error())
			return 2
		}
		l.PushString(buf.String())
		l.PushString("image/jpeg")
	}
	return 2
}

// image.dimensions(data) -> {width, height} | nil, err
// Reads only the header of PNG/JPEG/GIF/WebP image bytes.
func imageDimensions(l *lua.State) int {
	data, ok := l.ToString(1)
	if !ok {
		lua.Errorf(l, "image.dimensions expects (data)")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader([]byte(data)))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	l.CreateTable(0, 2)
	pushIntField(l, -1, "width", cfg.Width)
	pushIntField(l, -1, "height", cfg.Height)
	return 1
}
