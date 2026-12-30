package main

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	lua "github.com/Shopify/go-lua"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func testEngine() *Engine {
	return NewEngine(nil, zerolog.New(io.Discard))
}

func loadLua(t *testing.T, l *lua.State, src string) {
	t.Helper()
	if err := l.Load(bytes.NewReader([]byte(src)), "test", "t"); err != nil {
		t.Fatalf("load lua: %v", err)
	}
	if err := l.ProtectedCall(0, 0, 0); err != nil {
		msg, _ := l.ToString(-1)
		l.Pop(1)
		t.Fatalf("run lua %q: %v (%s)", src, err, msg)
	}
}

func globalField(t *testing.T, l *lua.State, global, field string) string {
	t.Helper()
	l.Global(global)
	l.Field(-1, field)
	defer l.Pop(2)
	s, ok := l.ToString(-1)
	if !ok {
		t.Fatalf("%s.%s is not a string (type %s)", global, field, l.TypeOf(-1))
	}
	return s
}

func globalString(t *testing.T, l *lua.State, global string) string {
	t.Helper()
	l.Global(global)
	defer l.Pop(1)
	s, ok := l.ToString(-1)
	if !ok {
		t.Fatalf("%s is not a string (type %s)", global, l.TypeOf(-1))
	}
	return s
}

// makeMessageEvent builds a parsed m.room.message event with the given body.
func makeMessageEvent(body string) *event.Event {
	raw, _ := json.Marshal(map[string]interface{}{
		"msgtype": "m.text",
		"body":    body,
	})
	evt := &event.Event{
		Sender:  id.UserID("@alice:example.org"),
		Type:    event.EventMessage,
		ID:      id.EventID("$test1"),
		RoomID:  id.RoomID("!room:example.org"),
		Content: event.Content{VeryRaw: raw},
	}
	if err := evt.Content.ParseRaw(event.EventMessage); err != nil {
		panic(err)
	}
	return evt
}
