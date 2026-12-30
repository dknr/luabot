package main

import (
	"net/url"
	"sort"

	lua "github.com/Shopify/go-lua"
)

// url.parse(s) -> {scheme, host, hostname, port, path, query, fragment} | nil, err
// query maps each key to an array of values (in order of appearance).
func urlParse(l *lua.State) int {
	u, err := url.Parse(lua.CheckString(l, 1))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	l.CreateTable(0, 7)
	pushStringField(l, -1, "scheme", u.Scheme)
	pushStringField(l, -1, "host", u.Host)
	pushStringField(l, -1, "hostname", u.Hostname())
	pushStringField(l, -1, "port", u.Port())
	pushStringField(l, -1, "path", u.Path)
	pushStringField(l, -1, "fragment", u.Fragment)
	l.PushString("query")
	l.CreateTable(0, len(u.Query()))
	for _, key := range sortedKeys(u.Query()) {
		l.PushString(key)
		l.CreateTable(len(u.Query()[key]), 0)
		for i, v := range u.Query()[key] {
			l.PushString(v)
			l.RawSetInt(-2, i+1)
		}
		l.SetTable(-3)
	}
	l.SetTable(-3)
	return 1
}

func sortedKeys(v url.Values) []string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// url.build(parts) -> string. parts may set scheme, host, path, query
// (key -> string or array of strings) and fragment. Query keys are sorted.
func urlBuild(l *lua.State) int {
	if !l.IsTable(1) {
		lua.Errorf(l, "url.build expects a table")
	}
	var u url.URL
	u.Scheme, _ = getStringField(l, 1, "scheme")
	u.Host, _ = getStringField(l, 1, "host")
	u.Path, _ = getStringField(l, 1, "path")
	u.Fragment, _ = getStringField(l, 1, "fragment")
	if getTableField(l, 1, "query") {
		vals := make(url.Values)
		l.PushNil()
		for l.Next(-2) {
			key, ok := l.ToString(-2)
			if !ok {
				l.Pop(1)
				continue
			}
			if s, ok := l.ToString(-1); ok {
				vals.Add(key, s)
			} else if l.IsTable(-1) {
				l.PushNil()
				for l.Next(-2) {
					if s, ok := l.ToString(-1); ok {
						vals.Add(key, s)
					}
					l.Pop(1)
				}
			}
			l.Pop(1)
		}
		u.RawQuery = vals.Encode()
	}
	l.PushString(u.String())
	return 1
}
