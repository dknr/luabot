package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	lua "github.com/Shopify/go-lua"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Debug harness: run one Lua script in isolation against a single synthetic
// message, with real http/url/json bindings but bot.* calls printed to
// stdout instead of sent over Matrix. No login, no config file.
//
// Usage: ./luabot -debug-script scripts/linkbot.lua -debug-message "see https://x.com/…"

// overrideFn replaces a field of a global Lua table with a Go function.
func overrideFn(l *lua.State, tableName, field string, fn lua.Function) {
	l.Global(tableName)
	l.PushGoFunction(fn)
	l.SetField(-2, field)
	l.Pop(1)
}

// debugBot records bot.* calls and prints them.
type debugBot struct {
	replies int
	sends   int
	joins   []id.RoomID
}

func (d *debugBot) reply(l *lua.State) int {
	d.replies++
	fmt.Printf("[bot.reply] body=%q formatted_body=%q format=%q msg_type=%q\n",
		orEmpty(getStringField(l, 2, "body")),
		orEmpty(getStringField(l, 2, "formatted_body")),
		orEmpty(getStringField(l, 2, "format")),
		orEmpty(getStringField(l, 2, "msg_type")))
	return 0
}

func (d *debugBot) send(l *lua.State) int {
	d.sends++
	if l.IsTable(2) {
		fmt.Printf("[bot.send] room=%q body=%q formatted_body=%q\n",
			lua.CheckString(l, 1),
			orEmpty(getStringField(l, 2, "body")),
			orEmpty(getStringField(l, 2, "formatted_body")))
	} else {
		fmt.Printf("[bot.send] room=%q body=%q\n", lua.CheckString(l, 1), lua.CheckString(l, 2))
	}
	return 0
}

func (d *debugBot) react(l *lua.State) int {
	fmt.Printf("[bot.react] room=%q event=%q emoji=%q\n",
		lua.CheckString(l, 1), lua.CheckString(l, 2), lua.CheckString(l, 3))
	return 0
}

func (d *debugBot) upload(l *lua.State) int {
	data, _ := l.ToString(1)
	fmt.Printf("[bot.upload] filename=%q content_type=%q bytes=%d -> mxc://debug.example.org/fake\n", lua.CheckString(l, 2), lua.CheckString(l, 3), len(data))
	l.PushString("mxc://debug.example.org/fake")
	return 1
}

func (d *debugBot) sendImage(l *lua.State) int {
	fmt.Printf("[bot.send_image] mxc=%q filename=%q content_type=%q\n", lua.CheckString(l, 2), lua.CheckString(l, 3), lua.CheckString(l, 4))
	l.PushBoolean(true)
	return 1
}

// post answers http.post with a canned chat completion, printing the request
// body so the script's request shape can be inspected.
func (d *debugBot) post(l *lua.State) int {
	fmt.Printf("[http.post] url=%q body=%s\n", lua.CheckString(l, 1), lua.CheckString(l, 2))
	l.CreateTable(0, 4)
	pushIntField(l, -1, "status", 200)
	pushStringField(l, -1, "final_url", lua.CheckString(l, 1))
	pushStringField(l, -1, "body", `{"choices":[{"message":{"role":"assistant","content":"**grug** approves."}}]}`)
	l.PushString("headers")
	l.CreateTable(0, 0)
	l.SetTable(-3)
	return 1
}

func (d *debugBot) typing(l *lua.State) int {
	fmt.Printf("[bot.typing] room=%q on=%v\n", lua.CheckString(l, 1), l.ToBoolean(2))
	return 0
}

func (d *debugBot) join(l *lua.State) int {
	room := id.RoomID(lua.CheckString(l, 1))
	d.joins = append(d.joins, room)
	fmt.Printf("[bot.join] room=%q\n", room)
	return 0
}

func orEmpty(s string, ok bool) string { return s }

func runDebugScript(path, message string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	log := zerolog.New(zerolog.NewConsoleWriter(func(w *zerolog.ConsoleWriter) {
		w.TimeFormat = "15:04:05.000"
	})).With().Timestamp().Logger()
	engine := NewEngine(nil, log) // nil bot: bot.* are stubbed below, never called for real

	ss, err := engine.newScriptStateFromBytes(path, data)
	if err != nil {
		return fmt.Errorf("load %s: %w", path, err)
	}
	debug := &debugBot{}
	overrideFn(ss.l, "bot", "reply", debug.reply)
	overrideFn(ss.l, "bot", "send", debug.send)
	overrideFn(ss.l, "bot", "react", debug.react)
	overrideFn(ss.l, "bot", "join", debug.join)
	overrideFn(ss.l, "bot", "upload", debug.upload)
	overrideFn(ss.l, "bot", "send_image", debug.sendImage)
	overrideFn(ss.l, "http", "post", debug.post)
	overrideFn(ss.l, "bot", "typing", debug.typing)

	evt := buildMessageEvent(message)
	engine.track(evt)
	engine.dispatch(ss, "_message_handlers", context.Background(), evt)
	engine.untrack(evt)

	if debug.replies == 0 && debug.sends == 0 && len(debug.joins) == 0 {
		fmt.Println("(no bot.* calls)")
	}
	return nil
}

func buildMessageEvent(body string) *event.Event {
	raw, _ := json.Marshal(map[string]interface{}{
		"msgtype": "m.text",
		"body":    body,
	})
	evt := &event.Event{
		Sender:  id.UserID("@debug:example.org"),
		Type:    event.EventMessage,
		ID:      id.EventID("$debug1"),
		RoomID:  id.RoomID("!debug:example.org"),
		Content: event.Content{VeryRaw: raw},
	}
	if err := evt.Content.ParseRaw(event.EventMessage); err != nil {
		panic(err)
	}
	return evt
}
