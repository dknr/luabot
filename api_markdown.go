package main

import (
	"bytes"

	lua "github.com/Shopify/go-lua"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

// renderer converts Markdown to Matrix's custom HTML format (headings,
// tables, strikethrough, task lists, etc.).
var renderer = goldmark.New(
	goldmark.WithExtensions(
		extension.GFM,
		extension.Strikethrough,
		extension.Table,
		extension.TaskList,
	),
)

// markdown.render(md) -> HTML string. Returns "" for empty input.
func markdownRender(l *lua.State) int {
	md := lua.CheckString(l, 1)
	if md == "" {
		l.PushString("")
		return 1
	}
	var buf bytes.Buffer
	if err := renderer.Convert([]byte(md), &buf); err != nil {
		l.PushString("")
		return 1
	}
	l.PushString(buf.String())
	return 1
}
