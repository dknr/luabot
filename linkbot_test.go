package main

import (
	"context"
	"os"
	"strings"
	"testing"

	lua "github.com/Shopify/go-lua"
)

// stubHTTP answers http.get from a fixed fixture and records calls.
type stubHTTP struct {
	status   int
	finalURL string
	body     string
	fail     bool

	calls     int
	lastURL   string
	lastAllow []string
}

func (s *stubHTTP) get(l *lua.State) int {
	s.calls++
	s.lastURL = lua.CheckString(l, 1)
	if l.IsTable(2) {
		if getTableField(l, 2, "allow_hosts") {
			s.lastAllow = stringSliceFromTable(l, -1)
			l.Pop(1)
		}
	}
	if s.fail {
		l.PushNil()
		l.PushString("boom")
		return 2
	}
	l.CreateTable(0, 4)
	pushIntField(l, -1, "status", s.status)
	pushStringField(l, -1, "final_url", s.finalURL)
	pushStringField(l, -1, "body", s.body)
	l.PushString("headers")
	l.CreateTable(0, 0)
	l.SetTable(-3)
	return 1
}

// stubBot records bot.reply calls instead of sending Matrix messages.
type stubBot struct {
	calls         int
	lastBody      string
	lastFormatted string
	lastFormat    string
	lastMsgType   string
}

func (s *stubBot) reply(l *lua.State) int {
	s.calls++
	s.lastBody, _ = getStringField(l, 2, "body")
	s.lastFormatted, _ = getStringField(l, 2, "formatted_body")
	s.lastFormat, _ = getStringField(l, 2, "format")
	s.lastMsgType, _ = getStringField(l, 2, "msg_type")
	return 0
}

func overrideFn(l *lua.State, tableName, field string, fn lua.Function) {
	l.Global(tableName)
	l.PushGoFunction(fn)
	l.SetField(-2, field)
	l.Pop(1)
}

func loadLinkbot(t *testing.T, e *Engine) *scriptState {
	t.Helper()
	data, err := os.ReadFile("scripts/linkbot.lua")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := e.newScriptStateFromBytes("scripts/linkbot.lua", data)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

const ogFixture = `<html><head>
<meta content="Repo Title" property="og:title">
<meta property="og:description" content="A repo &amp; description">
<meta name="og:url" content="https://github.com/foo/bar?utm_source=twitter">
<meta property="og:image" content="https://github.com/img.png">
</head></html>`

func TestLinkbotGitHubPreview(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	httpStub := &stubHTTP{status: 200, finalURL: "https://github.com/foo/bar", body: ogFixture}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)

	evt := makeMessageEvent("check out https://github.com/foo/bar")
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if httpStub.calls != 1 {
		t.Fatalf("http.get calls = %d, want 1", httpStub.calls)
	}
	if !contains(httpStub.lastAllow, "github.com") || !contains(httpStub.lastAllow, "x.com") {
		t.Errorf("allow_hosts = %v", httpStub.lastAllow)
	}
	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	wantBody := "Repo Title\nA repo & description\nhttps://github.com/foo/bar"
	if botStub.lastBody != wantBody {
		t.Errorf("body = %q, want %q", botStub.lastBody, wantBody)
	}
	if !strings.Contains(botStub.lastFormatted, `<a href="https://github.com/foo/bar">Repo Title</a>`) {
		t.Errorf("formatted_body missing cleaned title link: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<blockquote>A repo &amp; description</blockquote>`) {
		t.Errorf("formatted_body missing blockquote: %q", botStub.lastFormatted)
	}
	if botStub.lastFormat != "html" || botStub.lastMsgType != "notice" {
		t.Errorf("format=%q msg_type=%q, want html/notice", botStub.lastFormat, botStub.lastMsgType)
	}
}

func TestLinkbotSkipsDisallowed(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	httpStub := &stubHTTP{status: 200, finalURL: "https://evil.com/x", body: ogFixture}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)

	evt := makeMessageEvent("https://evil.com/payload")
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if httpStub.calls != 0 || botStub.calls != 0 {
		t.Errorf("disallowed link: http calls=%d reply calls=%d, want 0/0", httpStub.calls, botStub.calls)
	}
}

func TestLinkbotXCleansTrackingParams(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://x.com/user/status/123?s=20&t=foo&utm_source=x"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: `<meta property="og:title" content="Tweet"><meta property="og:url" content="` + link + `">`}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastFormatted, `href="https://x.com/user/status/123"`) {
		t.Errorf("tracking params not stripped: %q", botStub.lastFormatted)
	}
	if strings.Contains(botStub.lastFormatted, "?s=20") || strings.Contains(botStub.lastBody, "utm_source") {
		t.Errorf("tracking params leaked: body=%q formatted=%q", botStub.lastBody, botStub.lastFormatted)
	}
}

func TestLinkbotSkipsBadResponses(t *testing.T) {
	for _, tc := range []struct {
		name string
		stub stubHTTP
	}{
		{"status 404", stubHTTP{status: 404, finalURL: "https://github.com/foo/bar", body: "nope"}},
		{"fetch error", stubHTTP{fail: true}},
		{"final_url off whitelist", stubHTTP{status: 200, finalURL: "https://evil.com/x", body: ogFixture}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEngine()
			ss := loadLinkbot(t, e)
			httpStub := tc.stub
			botStub := &stubBot{}
			overrideFn(ss.l, "http", "get", httpStub.get)
			overrideFn(ss.l, "bot", "reply", botStub.reply)

			evt := makeMessageEvent("https://github.com/foo/bar")
			e.track(evt)
			e.dispatch(ss, "_message_handlers", context.Background(), evt)
			e.untrack(evt)

			if botStub.calls != 0 {
				t.Errorf("bot.reply calls = %d, want 0", botStub.calls)
			}
		})
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
