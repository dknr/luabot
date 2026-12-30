package main

import (
	"testing"
)

func TestURLParseAndBuild(t *testing.T) {
	e := testEngine()
	ss, err := e.newScriptStateFromBytes("empty.lua", nil)
	if err != nil {
		t.Fatal(err)
	}
	l := ss.l

	loadLua(t, l, `parsed = url.parse("https://github.com/foo/bar?utm_source=x&q=1&q=2#frag")`)
	if got := globalField(t, l, "parsed", "scheme"); got != "https" {
		t.Errorf("scheme = %q", got)
	}
	if got := globalField(t, l, "parsed", "host"); got != "github.com" {
		t.Errorf("host = %q", got)
	}
	if got := globalField(t, l, "parsed", "path"); got != "/foo/bar" {
		t.Errorf("path = %q", got)
	}
	if got := globalField(t, l, "parsed", "fragment"); got != "frag" {
		t.Errorf("fragment = %q", got)
	}
	// query.q is a 1-based array with both values.
	l.Global("parsed")
	l.Field(-1, "query")
	l.Field(-1, "q")
	l.Length(-1)
	n, _ := l.ToNumber(-1)
	l.Pop(1) // length
	if int(n) != 2 {
		t.Errorf("query.q length = %v, want 2", n)
	}
	l.RawGetInt(-1, 1)
	if got, _ := l.ToString(-1); got != "1" {
		t.Errorf("query.q[1] = %q, want 1", got)
	}
	l.Pop(4) // value, q, query, parsed

	loadLua(t, l, `built = url.build({scheme="https", host="github.com", path="/foo", query={q={"1","2"}, utm_source={"x"}}})`)
	if got := globalString(t, l, "built"); got != "https://github.com/foo?q=1&q=2&utm_source=x" {
		t.Errorf("built = %q", got)
	}

	loadLua(t, l, `bad, err = url.parse("https://exa mple.com")`)
	l.Global("bad")
	if !l.IsNil(-1) {
		t.Error("expected nil for invalid URL")
	}
	l.Pop(1)
}

func TestJSONRoundTrip(t *testing.T) {
	e := testEngine()
	ss, err := e.newScriptStateFromBytes("empty.lua", nil)
	if err != nil {
		t.Fatal(err)
	}
	l := ss.l
	loadLua(t, l, `enc = json.encode({name="x", n=42, arr={"a","b"}})`)
	if got := globalString(t, l, "enc"); got != `{"arr":["a","b"],"n":42,"name":"x"}` {
		t.Errorf("encode = %s", got)
	}
	loadLua(t, l, `dec = json.decode('{"a":[1,2],"b":"hi"}')`)
	if got := globalField(t, l, "dec", "b"); got != "hi" {
		t.Errorf("dec.b = %q", got)
	}
	l.Global("dec")
	l.Field(-1, "a")
	l.Length(-1)
	n, _ := l.ToNumber(-1)
	l.Pop(1)
	if int(n) != 2 {
		t.Errorf("dec.a length = %v, want 2", n)
	}
	l.Pop(2)
}
