package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("X-Test", "yes")
			fmt.Fprint(w, "hello")
		case "/redir":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/big":
			fmt.Fprint(w, strings.Repeat("x", 100))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := testEngine()
	ss, err := e.newScriptStateFromBytes("empty.lua", nil)
	if err != nil {
		t.Fatal(err)
	}
	l := ss.l

	loadLua(t, l, fmt.Sprintf(`resp, err = http.get(%q)`, srv.URL+"/ok"))
	if got := globalField(t, l, "resp", "body"); got != "hello" {
		t.Errorf("body = %q", got)
	}
	if got := globalField(t, l, "resp", "final_url"); !strings.HasSuffix(got, "/ok") {
		t.Errorf("final_url = %q", got)
	}

	loadLua(t, l, fmt.Sprintf(`resp = http.get(%q)`, srv.URL+"/redir"))
	if got := globalField(t, l, "resp", "final_url"); !strings.HasSuffix(got, "/ok") {
		t.Errorf("redirect final_url = %q", got)
	}

	loadLua(t, l, fmt.Sprintf(`resp, err = http.get(%q, {allow_hosts={"example.com"}})`, srv.URL+"/redir"))
	l.Global("resp")
	if !l.IsNil(-1) {
		t.Error("expected nil resp when redirect leaves allow_hosts")
	}
	l.Pop(1)
	if got := globalString(t, l, "err"); !strings.Contains(got, "disallowed") {
		t.Errorf("err = %q, want disallowed", got)
	}

	loadLua(t, l, fmt.Sprintf(`resp, err = http.get(%q, {max_bytes=10})`, srv.URL+"/big"))
	l.Global("resp")
	if !l.IsNil(-1) {
		t.Error("expected nil resp when body exceeds max_bytes")
	}
	l.Pop(1)
	if got := globalString(t, l, "err"); !strings.Contains(got, "max_bytes") {
		t.Errorf("err = %q, want max_bytes", got)
	}
}
