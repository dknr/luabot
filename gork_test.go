package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	lua "github.com/Shopify/go-lua"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// stubLLM answers http.post with a canned chat completion and records the
// request bodies it received.
type stubLLM struct {
	mu       sync.Mutex
	calls    int
	requests []map[string]interface{}
	status   int
	body     string
	fail     bool
}

func (s *stubLLM) post(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	var req map[string]interface{}
	_ = json.Unmarshal([]byte(lua.CheckString(l, 2)), &req)
	s.requests = append(s.requests, req)
	if s.fail {
		l.PushNil()
		l.PushString("connection refused")
		return 2
	}
	l.CreateTable(0, 4)
	pushIntField(l, -1, "status", s.status)
	pushStringField(l, -1, "final_url", lua.CheckString(l, 1))
	pushStringField(l, -1, "body", s.body)
	l.PushString("headers")
	l.CreateTable(0, 0)
	l.SetTable(-3)
	return 1
}

func (s *stubLLM) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *stubLLM) lastRequest() map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return nil
	}
	return s.requests[len(s.requests)-1]
}

// stubSender records bot.send and bot.typing calls.
type stubSender struct {
	mu         sync.Mutex
	sends      int
	lastRoom   string
	lastBody   string
	lastFormat string
	lastHTML   string
	typingOn   []bool
}

func (s *stubSender) send(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends++
	s.lastRoom = lua.CheckString(l, 1)
	if l.IsTable(2) {
		s.lastBody, _ = getStringField(l, 2, "body")
		s.lastFormat, _ = getStringField(l, 2, "format")
		s.lastHTML, _ = getStringField(l, 2, "formatted_body")
	} else {
		s.lastBody = lua.CheckString(l, 2)
	}
	return 0
}

func (s *stubSender) typing(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typingOn = append(s.typingOn, l.ToBoolean(2))
	return 0
}

func (s *stubSender) sendCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sends
}

func loadGork(t *testing.T, e *Engine, section map[string]interface{}) *scriptState {
	t.Helper()
	e.SetScriptConfig(map[string]map[string]interface{}{"gork": section})
	data, err := os.ReadFile("scripts/gork.lua")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := e.newScriptStateFromBytes("scripts/gork.lua", data)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

func gorkSection() map[string]interface{} {
	return map[string]interface{}{
		"llm": map[string]interface{}{
			"base_url":         "http://llm.test/v1",
			"model":            "test-model",
			"max_history":      10,
			"history_timeout":  "15m",
			"reasoning_effort": "low",
			"max_tokens":       512,
		},
		"gork": map[string]interface{}{
			"system_prompt": "You are gork.",
			"mention":       "@gork:example.org",
			"markdown":      true,
		},
	}
}

func gorkEvent(body, formatted string, ts int64) *event.Event {
	raw := map[string]interface{}{"msgtype": "m.text", "body": body}
	if formatted != "" {
		raw["format"] = "org.matrix.custom.html"
		raw["formatted_body"] = formatted
	}
	data, _ := json.Marshal(raw)
	evt := &event.Event{
		Sender:    id.UserID("@alice:example.org"),
		Type:      event.EventMessage,
		ID:        id.EventID("$gork1"),
		RoomID:    id.RoomID("!room:example.org"),
		Timestamp: ts,
		Content:   event.Content{VeryRaw: data},
	}
	if err := evt.Content.ParseRaw(event.EventMessage); err != nil {
		panic(err)
	}
	return evt
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func llmReply(content string) string {
	data, _ := json.Marshal(map[string]interface{}{
		"choices": []interface{}{map[string]interface{}{
			"message": map[string]interface{}{"role": "assistant", "content": content},
		}},
	})
	return string(data)
}

func dispatchGork(e *Engine, ss *scriptState, evt *event.Event) {
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)
}

func TestGorkMentionReplies(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("**grug** says hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("@gork:example.org hello there", "", 1000))

	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
	if sender.lastBody != "**grug** says hi" {
		t.Errorf("body = %q", sender.lastBody)
	}
	if sender.lastFormat != "html" || !strings.Contains(sender.lastHTML, "<strong>grug</strong>") {
		t.Errorf("markdown not rendered: format=%q html=%q", sender.lastFormat, sender.lastHTML)
	}
	req := llm.lastRequest()
	if req["model"] != "test-model" || req["reasoning_effort"] != "low" || req["max_tokens"] != float64(512) {
		t.Errorf("request missing llm config: %v", req)
	}
	msgs, _ := req["messages"].([]interface{})
	if len(msgs) != 2 {
		t.Fatalf("messages = %v, want system + user", msgs)
	}
	if m0, _ := msgs[0].(map[string]interface{}); m0["content"] != "You are gork." {
		t.Errorf("system message = %v", msgs[0])
	}
	if m1, _ := msgs[1].(map[string]interface{}); m1["content"] != "@alice:example.org: @gork:example.org hello there" {
		t.Errorf("user message = %v", msgs[1])
	}
	if len(sender.typingOn) != 2 || !sender.typingOn[0] || sender.typingOn[1] {
		t.Errorf("typing calls = %v, want [true false]", sender.typingOn)
	}
}

func TestGorkNoMentionNoReply(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("just chatting", "", 1000))
	// Give the (non-)deferred job a chance to run.
	time.Sleep(50 * time.Millisecond)
	if llm.count() != 0 || sender.sendCount() != 0 {
		t.Fatalf("llm calls=%d sends=%d, want 0/0", llm.count(), sender.sendCount())
	}
}

func TestGorkHTMLMention(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("ack")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	html := `<a href="https://matrix.to/#/@gork:example.org">@gork</a> what is up?`
	dispatchGork(e, ss, gorkEvent("@gork what is up?", html, 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
}

func TestGorkLLMErrorRepliesFail(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{fail: true}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("@gork hi", "", 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
	if sender.lastBody != "gork fail. try again later." {
		t.Errorf("body = %q", sender.lastBody)
	}
}

func TestGorkHistoryTimeoutClears(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("ok")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	// First mention at t=0, second 16 minutes later (timeout is 15m).
	dispatchGork(e, ss, gorkEvent("@gork first", "", 0))
	waitFor(t, "first send", func() bool { return sender.sendCount() == 1 })
	dispatchGork(e, ss, gorkEvent("@gork second", "", 16*60*1000))
	waitFor(t, "second send", func() bool { return sender.sendCount() == 2 })

	req := llm.lastRequest()
	msgs, _ := req["messages"].([]interface{})
	if len(msgs) != 2 {
		t.Fatalf("messages after timeout = %v, want system + one user turn", msgs)
	}
}

func TestGorkMarkdownOff(t *testing.T) {
	e := testEngine()
	section := gorkSection()
	section["gork"].(map[string]interface{})["markdown"] = false
	ss := loadGork(t, e, section)
	llm := &stubLLM{status: 200, body: llmReply("# Hello")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("@gork hi", "", 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
	if sender.lastFormat != "" || sender.lastHTML != "" {
		t.Errorf("expected plain send, got format=%q html=%q", sender.lastFormat, sender.lastHTML)
	}
}
