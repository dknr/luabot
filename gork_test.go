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
	// Mimic the real bot.send: return the sent event's ID.
	l.PushString("$gork-sent-" + itoa(s.sends))
	return 1
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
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

// stubDownload answers bot.download with fixed bytes and records calls.
type stubDownload struct {
	mu    sync.Mutex
	calls int
	fail  bool
}

func (s *stubDownload) download(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.fail {
		l.PushNil()
		l.PushString("no media URL")
		return 2
	}
	l.PushString("FAKE-IMAGE")
	l.PushString("image/png")
	return 2
}

func (s *stubDownload) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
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

// gorkReplyEvent builds a message replying to target (m.in_reply_to form).
func gorkReplyEvent(body, target string, ts int64) *event.Event {
	raw := map[string]interface{}{
		"msgtype": "m.text",
		"body":    body,
		"m.relates_to": map[string]interface{}{
			"rel_type": "m.reply",
			"m.in_reply_to": map[string]interface{}{
				"event_id": target,
			},
		},
	}
	data, _ := json.Marshal(raw)
	return buildGorkEvent(data, ts, "!room:example.org")
}

// gorkThreadEvent builds a threaded reply to target (rel_type m.thread,
// no m.in_reply_to).
func gorkThreadEvent(body, target string, ts int64) *event.Event {
	raw := map[string]interface{}{
		"msgtype": "m.text",
		"body":    body,
		"m.relates_to": map[string]interface{}{
			"rel_type": "m.thread",
			"event_id": target,
		},
	}
	data, _ := json.Marshal(raw)
	return buildGorkEvent(data, ts, "!room:example.org")
}

func buildGorkEvent(data []byte, ts int64, room string) *event.Event {
	evt := &event.Event{
		Sender:    id.UserID("@alice:example.org"),
		Type:      event.EventMessage,
		ID:        id.EventID("$gork-reply"),
		RoomID:    id.RoomID(room),
		Timestamp: ts,
		Content:   event.Content{VeryRaw: data},
	}
	if err := evt.Content.ParseRaw(event.EventMessage); err != nil {
		panic(err)
	}
	return evt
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

func TestGorkReplyToGorkTriggers(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("first answer")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("@gork tell me something", "", 1000))
	waitFor(t, "first send", func() bool { return sender.sendCount() == 1 })

	// Reply to gork's first message (bot.send returned $gork-sent-1).
	dispatchGork(e, ss, gorkReplyEvent("and something else?", "$gork-sent-1", 2000))
	waitFor(t, "reply send", func() bool { return sender.sendCount() == 2 })
	if llm.count() != 2 {
		t.Fatalf("llm calls = %d, want 2", llm.count())
	}
}

func TestGorkReplyToUnknownDoesNotTrigger(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkReplyEvent("replying to someone else", "$someone-elses", 1000))
	time.Sleep(50 * time.Millisecond)
	if llm.count() != 0 || sender.sendCount() != 0 {
		t.Fatalf("llm calls=%d sends=%d, want 0/0", llm.count(), sender.sendCount())
	}
}

func TestGorkThreadReplyTriggers(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("thread answer")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("@gork start a thread", "", 1000))
	waitFor(t, "first send", func() bool { return sender.sendCount() == 1 })
	dispatchGork(e, ss, gorkThreadEvent("continuing the thread", "$gork-sent-1", 2000))
	waitFor(t, "thread send", func() bool { return sender.sendCount() == 2 })
}

func TestGorkReplyInOtherRoomDoesNotTrigger(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	// gork answers in !room:example.org; a reply to that ID in a different
	// room must not trigger (sent IDs are per-room).
	dispatchGork(e, ss, gorkEvent("@gork hi", "", 1000))
	waitFor(t, "first send", func() bool { return sender.sendCount() == 1 })

	raw := map[string]interface{}{
		"msgtype": "m.text",
		"body":    "reply in the wrong room",
		"m.relates_to": map[string]interface{}{
			"rel_type": "m.reply",
			"m.in_reply_to": map[string]interface{}{
				"event_id": "$gork-sent-1",
			},
		},
	}
	data, _ := json.Marshal(raw)
	dispatchGork(e, ss, buildGorkEvent(data, 2000, "!other:example.org"))
	time.Sleep(50 * time.Millisecond)
	if llm.count() != 1 {
		t.Fatalf("llm calls = %d, want 1 (only the mention)", llm.count())
	}
}

func TestGorkTriggerWord(t *testing.T) {
	e := testEngine()
	section := gorkSection()
	section["gork"].(map[string]interface{})["trigger_words"] = []interface{}{"cave"}
	ss := loadGork(t, e, section)
	llm := &stubLLM{status: 200, body: llmReply("cave talk")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("What's in the CAVE?", "", 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
}

func TestGorkTriggerWordNotSubstring(t *testing.T) {
	e := testEngine()
	section := gorkSection()
	section["gork"].(map[string]interface{})["trigger_words"] = []interface{}{"cave"}
	ss := loadGork(t, e, section)
	llm := &stubLLM{status: 200, body: llmReply("hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("the caveman jokes are old", "", 1000))
	time.Sleep(50 * time.Millisecond)
	if llm.count() != 0 || sender.sendCount() != 0 {
		t.Fatalf("llm calls=%d sends=%d, want 0/0", llm.count(), sender.sendCount())
	}
}

func TestGorkTriggerWordUnconfigured(t *testing.T) {
	// No trigger_words in the section: "cave" alone must not trigger.
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("hi")}
	sender := &stubSender{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)

	dispatchGork(e, ss, gorkEvent("cave", "", 1000))
	time.Sleep(50 * time.Millisecond)
	if llm.count() != 0 || sender.sendCount() != 0 {
		t.Fatalf("llm calls=%d sends=%d, want 0/0", llm.count(), sender.sendCount())
	}
}

func gorkImageEvent(caption string, ts int64) *event.Event {
	raw, _ := json.Marshal(map[string]interface{}{"msgtype": "m.image", "body": caption})
	evt := &event.Event{
		Sender:    id.UserID("@alice:example.org"),
		Type:      event.EventMessage,
		ID:        id.EventID("$gork-img"),
		RoomID:    id.RoomID("!room:example.org"),
		Timestamp: ts,
		Content:   event.Content{VeryRaw: raw},
	}
	if err := evt.Content.ParseRaw(event.EventMessage); err != nil {
		panic(err)
	}
	return evt
}

// countImageEntries reports how many messages in req carry image parts, and
// whether any text message mentions the [📷 image] placeholder.
func imageStats(req map[string]interface{}) (images int, placeholders int) {
	msgs, _ := req["messages"].([]interface{})
	for _, m := range msgs {
		msg, _ := m.(map[string]interface{})
		if msg == nil {
			continue
		}
		switch c := msg["content"].(type) {
		case []interface{}:
			for _, part := range c {
				if p, _ := part.(map[string]interface{}); p != nil && p["type"] == "image_url" {
					images++
				}
			}
		case string:
			if strings.Contains(c, "[📷 image]") {
				placeholders++
			}
		}
	}
	return images, placeholders
}

func TestGorkImageThenMention(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("a fake image")}
	sender := &stubSender{}
	down := &stubDownload{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)
	overrideFn(ss.l, "bot", "download", down.download)
	rsz := &stubResize{}
	overrideFn(ss.l, "image", "resize", rsz.resize)

	dispatchGork(e, ss, gorkImageEvent("look at this", 1000))
	waitFor(t, "download", func() bool { return down.count() == 1 })
	if rsz.lastW != 1024 || rsz.lastH != 1024 {
		t.Fatalf("resize box = %vx%v, want 1024x1024", rsz.lastW, rsz.lastH)
	}
	if llm.count() != 0 {
		t.Fatalf("untriggered image triggered LLM call (%d)", llm.count())
	}

	dispatchGork(e, ss, gorkEvent("@gork what is this?", "", 2000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })

	req := llm.lastRequest()
	images, _ := imageStats(req)
	if images != 1 {
		t.Fatalf("image parts in request = %d, want 1", images)
	}
	// The data URI must carry the downloaded bytes.
	msgs, _ := req["messages"].([]interface{})
	for _, m := range msgs {
		msg, _ := m.(map[string]interface{})
		if parts, _ := msg["content"].([]interface{}); len(parts) > 0 {
			if p, _ := parts[0].(map[string]interface{}); p != nil {
				iu, _ := p["image_url"].(map[string]interface{})
				if iu == nil || !strings.HasPrefix(iu["url"].(string), "data:image/png;base64,RkFLRS1JTUFHRQ==") {
					t.Errorf("unexpected image_url part: %v", p)
				}
			}
		}
	}
}

func TestGorkTriggeredImageCaption(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("caption answer")}
	sender := &stubSender{}
	down := &stubDownload{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)
	overrideFn(ss.l, "bot", "download", down.download)
	rsz := &stubResize{}
	overrideFn(ss.l, "image", "resize", rsz.resize)

	dispatchGork(e, ss, gorkImageEvent("@gork what is this?", 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
	if down.count() != 1 || llm.count() != 1 {
		t.Fatalf("downloads=%d llm=%d, want 1/1", down.count(), llm.count())
	}
	images, _ := imageStats(llm.lastRequest())
	if images != 1 {
		t.Fatalf("image parts = %d, want 1", images)
	}
}

func TestGorkImageDownloadFailure(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("text only")}
	sender := &stubSender{}
	down := &stubDownload{fail: true}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)
	overrideFn(ss.l, "bot", "download", down.download)
	rsz := &stubResize{}
	overrideFn(ss.l, "image", "resize", rsz.resize)

	dispatchGork(e, ss, gorkImageEvent("@gork describe this", 1000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })
	images, placeholders := imageStats(llm.lastRequest())
	if images != 0 || placeholders != 1 {
		t.Fatalf("images=%d placeholders=%d, want 0/1", images, placeholders)
	}
}

func TestGorkImageEviction(t *testing.T) {
	e := testEngine()
	ss := loadGork(t, e, gorkSection())
	llm := &stubLLM{status: 200, body: llmReply("ok")}
	sender := &stubSender{}
	down := &stubDownload{}
	overrideFn(ss.l, "http", "post", llm.post)
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", sender.typing)
	overrideFn(ss.l, "bot", "download", down.download)
	rsz := &stubResize{}
	overrideFn(ss.l, "image", "resize", rsz.resize)

	for i := 1; i <= 4; i++ {
		dispatchGork(e, ss, gorkImageEvent("pic "+itoa(i), int64(i*1000)))
	}
	waitFor(t, "4 downloads", func() bool { return down.count() == 4 })
	dispatchGork(e, ss, gorkEvent("@gork go", "", 5000))
	waitFor(t, "bot.send", func() bool { return sender.sendCount() == 1 })

	images, _ := imageStats(llm.lastRequest())
	if images != 3 {
		t.Fatalf("images=%d, want 3", images)
	}
	// The demoted oldest image is a plain text user entry: 4 image-derived
	// entries + the mention = 5 user messages, 3 of them multimodal.
	msgs, _ := llm.lastRequest()["messages"].([]interface{})
	users := 0
	for _, m := range msgs {
		if msg, _ := m.(map[string]interface{}); msg != nil && msg["role"] == "user" {
			users++
		}
	}
	if users != 5 {
		t.Fatalf("user messages = %d, want 5", users)
	}
}

// stubResize is an identity image.resize stub that records the box used.
type stubResize struct {
	mu    sync.Mutex
	lastW float64
	lastH float64
	calls int
}

func (s *stubResize) resize(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.lastW, _ = l.ToNumber(2)
	s.lastH, _ = l.ToNumber(3)
	l.PushString(lua.CheckString(l, 1))
	l.PushString("image/png")
	return 2
}
