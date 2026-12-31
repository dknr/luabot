package main

import (
	"encoding/base64"

	lua "github.com/Shopify/go-lua"
)

// base64.encode(data) -> standard base64 string.
func base64Encode(l *lua.State) int {
	l.PushString(base64.StdEncoding.EncodeToString([]byte(lua.CheckString(l, 1))))
	return 1
}
