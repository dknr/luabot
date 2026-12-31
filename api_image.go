package main

import (
	"bytes"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	lua "github.com/Shopify/go-lua"
	_ "golang.org/x/image/webp"
)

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
