package main

import (
	"encoding/json"

	lua "github.com/Shopify/go-lua"
)

// json.encode(value) -> string | nil, err
func jsonEncode(l *lua.State) int {
	b, err := json.Marshal(luaToGo(l, 1))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	l.PushString(string(b))
	return 1
}

// json.decode(string) -> value | nil, err. JSON numbers decode as Lua numbers,
// objects as tables, arrays as 1-based tables.
func jsonDecode(l *lua.State) int {
	var v interface{}
	if err := json.Unmarshal([]byte(lua.CheckString(l, 1)), &v); err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	pushGoValue(l, v)
	return 1
}
