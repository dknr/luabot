package main

import (
	"encoding/json"
	"fmt"
	"sort"

	lua "github.com/Shopify/go-lua"
)

// Helpers for talking to a lua.State with explicit stack discipline: every
// helper that pushes leaves exactly the documented values on the stack.

// pushStringField sets table[key] = value, where table is at index.
func pushStringField(l *lua.State, index int, key, value string) {
	index = l.AbsIndex(index)
	l.PushString(key)
	l.PushString(value)
	l.SetTable(index)
}

// pushIntField sets table[key] = value, where table is at index.
func pushIntField(l *lua.State, index int, key string, value int) {
	index = l.AbsIndex(index)
	l.PushString(key)
	l.PushInteger(value)
	l.SetTable(index)
}

// pushBoolField sets table[key] = value, where table is at index.
func pushBoolField(l *lua.State, index int, key string, value bool) {
	index = l.AbsIndex(index)
	l.PushString(key)
	l.PushBoolean(value)
	l.SetTable(index)
}

// getStringField reads table[key] as a string. It reports false (and leaves
// the stack unchanged) when the field is missing or not a string.
func getStringField(l *lua.State, index int, key string) (string, bool) {
	l.Field(index, key)
	defer l.Pop(1)
	s, ok := l.ToString(-1)
	return s, ok
}

// getNumberField reads table[key] as a number.
func getNumberField(l *lua.State, index int, key string) (float64, bool) {
	l.Field(index, key)
	defer l.Pop(1)
	return l.ToNumber(-1)
}

// getTableField reads table[key]; on success the table is left on top of the
// stack and the caller must pop it.
func getTableField(l *lua.State, index int, key string) bool {
	l.Field(index, key)
	return l.IsTable(-1)
}

// pushGoValue pushes a Go value as a Lua value.
func pushGoValue(l *lua.State, v interface{}) {
	switch t := v.(type) {
	case nil:
		l.PushNil()
	case bool:
		l.PushBoolean(t)
	case string:
		l.PushString(t)
	case float64:
		l.PushNumber(t)
	case float32:
		l.PushNumber(float64(t))
	case int:
		l.PushInteger(t)
	case int64:
		l.PushInteger(int(t))
	case uint64:
		l.PushUnsigned(uint(t))
	case json.Number:
		n, err := t.Float64()
		if err != nil {
			l.PushNil()
			return
		}
		l.PushNumber(n)
	case []interface{}:
		l.CreateTable(len(t), 0)
		for i, elem := range t {
			pushGoValue(l, elem)
			l.RawSetInt(-2, i+1)
		}
	case map[string]interface{}:
		l.CreateTable(0, len(t))
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			l.PushString(k)
			pushGoValue(l, t[k])
			l.SetTable(-3)
		}
	default:
		l.PushString(fmt.Sprintf("%v", t))
	}
}

// luaToGo converts the Lua value at index to a Go value. Tables become
// []interface{} when their keys are exactly 1..n, otherwise map[string]interface{}.
// The stack is left unchanged.
func luaToGo(l *lua.State, index int) interface{} {
	index = l.AbsIndex(index)
	switch l.TypeOf(index) {
	case lua.TypeNil:
		return nil
	case lua.TypeBoolean:
		return l.ToBoolean(index)
	case lua.TypeNumber:
		n, _ := l.ToNumber(index)
		return n
	case lua.TypeString:
		s, _ := l.ToString(index)
		return s
	case lua.TypeTable:
		// Collect entries first (Next mutates the stack).
		type entry struct {
			key, val interface{}
			keyInt   int
			isInt    bool
		}
		var entries []entry
		l.PushNil()
		for l.Next(index) {
			var e entry
			if n, ok := l.ToNumber(-2); ok && float64(int(n)) == n {
				e.keyInt, e.isInt = int(n), true
			} else if s, ok := l.ToString(-2); ok {
				e.key = s
			} else {
				l.Pop(1)
				break
			}
			e.val = luaToGo(l, -1)
			entries = append(entries, e)
			l.Pop(1)
		}
		// Array if keys are exactly 1..len.
		isArray := len(entries) > 0
		for _, e := range entries {
			if !e.isInt {
				isArray = false
				break
			}
		}
		if isArray {
			arr := make([]interface{}, len(entries))
			for _, e := range entries {
				if e.keyInt < 1 || e.keyInt > len(entries) {
					isArray = false
					break
				}
				arr[e.keyInt-1] = e.val
			}
			if isArray {
				return arr
			}
		}
		m := make(map[string]interface{}, len(entries))
		for _, e := range entries {
			if s, ok := e.key.(string); ok {
				m[s] = e.val
			}
		}
		return m
	default:
		return nil
	}
}

// stringSliceFromTable reads a 1-based string array table (at index) into a
// Go slice. The stack is left unchanged.
func stringSliceFromTable(l *lua.State, index int) []string {
	index = l.AbsIndex(index)
	var out []string
	l.PushNil()
	for l.Next(index) {
		if s, ok := l.ToString(-1); ok {
			out = append(out, s)
		}
		l.Pop(1)
	}
	return out
}
