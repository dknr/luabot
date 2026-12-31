package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	lua "github.com/Shopify/go-lua"
	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/dknr/ragecore"
)

// prelude defines the handler registry used by on_message / on_event.
// Scripts register handlers; the engine calls them from dispatch.
const prelude = `
_message_handlers = {}
_event_handlers = {}
function on_message(fn)
  assert(type(fn) == "function", "on_message expects a function")
  _message_handlers[#_message_handlers + 1] = fn
end
function on_event(fn)
  assert(type(fn) == "function", "on_event expects a function")
  _event_handlers[#_event_handlers + 1] = fn
end
`

// scriptState is one loaded .lua file in its own lua.State. States are
// independent, so a script cannot corrupt another's globals.
type scriptState struct {
	engine *Engine
	name   string
	l      *lua.State
	mu     sync.Mutex // guards l and ctx
	ctx    context.Context

	jobs      chan deferredJob // lazily created by bot.defer; nil until first use
	deferNext int              // serial for parked deferred functions
}

// Engine loads Lua scripts and dispatches Matrix events to them. The Go side
// exposes only generic primitives (bot, http, url, json, log); all
// application logic lives in Lua.
type Engine struct {
	bot *ragecore.Bot
	log zerolog.Logger

	mu           sync.RWMutex
	states       []*scriptState
	scriptConfig map[string]map[string]interface{} // by script filename stem

	eventsMu  sync.Mutex
	events    map[id.EventID]*event.Event // in-flight events, for bot.reply
	eventRefs map[id.EventID]int          // refcount: dispatch + bot.defer pins
}

func NewEngine(bot *ragecore.Bot, log zerolog.Logger) *Engine {
	return &Engine{bot: bot, log: log, events: make(map[id.EventID]*event.Event), eventRefs: make(map[id.EventID]int), scriptConfig: make(map[string]map[string]interface{})}
}

// SetScriptConfig replaces the per-script config sections. Scripts loaded
// afterwards see their own section as the Lua global `config`.
func (e *Engine) SetScriptConfig(sections map[string]map[string]interface{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.scriptConfig = sections
}

// LoadDir loads every .lua file in dir (sorted) into fresh states and swaps
// them in atomically. On any error the current states are kept.
func (e *Engine) LoadDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read scripts dir: %w", err)
	}
	var names []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".lua") {
			names = append(names, ent.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return fmt.Errorf("no .lua scripts in %s", dir)
	}
	var loaded []*scriptState
	for _, name := range names {
		path := filepath.Join(dir, name)
		ss, err := e.newScriptState(path)
		if err != nil {
			return fmt.Errorf("load %s: %w", path, err)
		}
		loaded = append(loaded, ss)
	}
	e.mu.Lock()
	e.states = loaded
	e.mu.Unlock()
	e.log.Info().Str("dir", dir).Int("scripts", len(loaded)).Msg("Loaded scripts")
	return nil
}

func (e *Engine) newScriptState(path string) (*scriptState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return e.newScriptStateFromBytes(path, data)
}

func (e *Engine) newScriptStateFromBytes(path string, data []byte) (*scriptState, error) {
	l := lua.NewState()
	lua.BaseOpen(l)
	for _, lib := range []struct {
		name string
		open lua.Function
	}{{"string", lua.StringOpen}, {"table", lua.TableOpen}, {"math", lua.MathOpen}} {
		lua.Require(l, lib.name, lib.open, true)
		l.Pop(1)
	}
	ss := &scriptState{engine: e, name: path, l: l}
	e.registerAPIs(ss)
	// Each script gets only its own section (keyed by filename stem) as the
	// Lua global `config`; no other script's section, and no ragecore
	// credentials, are visible to it.
	e.mu.RLock()
	section := e.scriptConfig[strings.TrimSuffix(filepath.Base(path), ".lua")]
	e.mu.RUnlock()
	if section == nil {
		section = map[string]interface{}{}
	}
	pushGoValue(l, section)
	l.SetGlobal("config")
	if err := e.runChunk(l, []byte(prelude), path+":prelude"); err != nil {
		return nil, fmt.Errorf("prelude: %w", err)
	}
	if err := e.runChunk(l, data, path); err != nil {
		return nil, err
	}
	return ss, nil
}

// runChunk loads source as text-only ("t") and runs it protected.
func (e *Engine) runChunk(l *lua.State, src []byte, name string) error {
	if err := l.Load(bytes.NewReader(src), name, "t"); err != nil {
		return err
	}
	if err := l.ProtectedCall(0, 0, 0); err != nil {
		msg, _ := l.ToString(-1)
		l.Pop(1)
		if msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

func (e *Engine) snapshot() []*scriptState {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]*scriptState(nil), e.states...)
}

// DispatchMessage is registered with ragecore.Bot.OnMessage.
func (e *Engine) DispatchMessage(ctx context.Context, evt *event.Event) {
	e.track(evt)
	defer e.untrack(evt)
	for _, ss := range e.snapshot() {
		e.dispatch(ss, "_message_handlers", ctx, evt)
	}
}

// DispatchEvent is registered with ragecore.Bot.OnEvent.
func (e *Engine) DispatchEvent(ctx context.Context, evt *event.Event) {
	e.track(evt)
	defer e.untrack(evt)
	for _, ss := range e.snapshot() {
		e.dispatch(ss, "_event_handlers", ctx, evt)
	}
}

func (e *Engine) track(evt *event.Event) {
	e.eventsMu.Lock()
	e.events[evt.ID] = evt
	e.eventRefs[evt.ID]++
	e.eventsMu.Unlock()
}

// untrack drops one reference; the event leaves the registry when the last
// reference (dispatch, or a bot.defer pin) goes away.
func (e *Engine) untrack(evt *event.Event) {
	e.eventsMu.Lock()
	if e.eventRefs[evt.ID] > 1 {
		e.eventRefs[evt.ID]--
	} else {
		delete(e.eventRefs, evt.ID)
		delete(e.events, evt.ID)
	}
	e.eventsMu.Unlock()
}

func (e *Engine) lookup(evtID id.EventID) (*event.Event, bool) {
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	evt, ok := e.events[evtID]
	return evt, ok
}

func (e *Engine) dispatch(ss *scriptState, handlers string, ctx context.Context, evt *event.Event) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.ctx = ctx
	defer func() { ss.ctx = nil }()

	l := ss.l
	l.Global(handlers)
	if !l.IsTable(-1) {
		l.Pop(1)
		return
	}
	l.Length(-1)
	n, _ := l.ToNumber(-1)
	l.Pop(1) // length
	for i := 1; i <= int(n); i++ {
		l.RawGetInt(-1, i) // handler function
		if !l.IsFunction(-1) {
			l.Pop(1)
			continue
		}
		e.pushEventTable(l, evt)
		if err := l.ProtectedCall(1, 0, 0); err != nil {
			msg, _ := l.ToString(-1)
			l.Pop(1)
			e.log.Error().Err(err).Str("script", ss.name).Str("handler", handlers).
				Str("error", msg).Msg("Lua handler failed")
		}
	}
	l.Pop(1) // handlers table
}

func (e *Engine) pushEventTable(l *lua.State, evt *event.Event) {
	l.CreateTable(0, 8)
	pushStringField(l, -1, "type", evt.Type.String())
	pushStringField(l, -1, "room_id", evt.RoomID.String())
	pushStringField(l, -1, "sender", evt.Sender.String())
	pushStringField(l, -1, "id", evt.ID.String())
	stateKey := ""
	if evt.StateKey != nil {
		stateKey = *evt.StateKey
	}
	pushStringField(l, -1, "state_key", stateKey)
	membership := ""
	if evt.Type.Type == event.StateMember.Type {
		if m := evt.Content.AsMember(); m != nil {
			membership = string(m.Membership)
		}
	}
	pushStringField(l, -1, "membership", membership)
	body, formatted, replyTo, msgtype := "", "", "", ""
	if evt.Type == event.EventMessage {
		if msg := evt.Content.AsMessage(); msg != nil {
			body = msg.Body
			formatted = msg.FormattedBody
			msgtype = string(msg.MsgType)
			if msg.RelatesTo != nil {
				switch {
				case msg.RelatesTo.InReplyTo != nil && msg.RelatesTo.InReplyTo.EventID != "":
					replyTo = string(msg.RelatesTo.InReplyTo.EventID)
				case msg.RelatesTo.Type == event.RelThread || msg.RelatesTo.Type == "m.reply":
					replyTo = string(msg.RelatesTo.EventID)
				}
			}
		}
	}
	pushStringField(l, -1, "body", body)
	pushStringField(l, -1, "formatted_body", formatted)
	pushStringField(l, -1, "msgtype", msgtype)
	pushStringField(l, -1, "reply_to", replyTo)
	pushIntField(l, -1, "timestamp", int(evt.Timestamp))
}

// registerAPIs installs the generic Go bindings on ss's state. Functions
// capture ss so bot.* can use the dispatch context.
func (e *Engine) registerAPIs(ss *scriptState) {
	l := ss.l
	l.CreateTable(0, 0) // parked bot.defer functions, keyed by serial
	l.SetGlobal("_luabot_defer_fns")
	// bot
	l.CreateTable(0, 9)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "reply", Function: ss.botReply},
		{Name: "send", Function: ss.botSend},
		{Name: "react", Function: ss.botReact},
		{Name: "join", Function: ss.botJoin},
		{Name: "upload", Function: ss.botUpload},
		{Name: "send_image", Function: ss.botSendImage},
		{Name: "typing", Function: ss.botTyping},
		{Name: "defer", Function: ss.botDefer},
		{Name: "download", Function: ss.botDownload},
	}, 0)
	userID := ""
	if ss.engine.bot != nil && ss.engine.bot.Client() != nil {
		userID = ss.engine.bot.Client().UserID.String()
	}
	pushStringField(l, -1, "user_id", userID)
	l.SetGlobal("bot")
	// http
	l.CreateTable(0, 2)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "get", Function: ss.httpGet},
		{Name: "post", Function: ss.httpPost},
	}, 0)
	l.SetGlobal("http")
	// url
	l.CreateTable(0, 2)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "parse", Function: urlParse},
		{Name: "build", Function: urlBuild},
	}, 0)
	l.SetGlobal("url")
	// image
	l.CreateTable(0, 2)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "dimensions", Function: imageDimensions},
		{Name: "resize", Function: imageResize},
	}, 0)
	l.SetGlobal("image")
	// base64
	l.CreateTable(0, 1)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "encode", Function: base64Encode},
	}, 0)
	l.SetGlobal("base64")
	// markdown
	l.CreateTable(0, 1)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "render", Function: markdownRender},
	}, 0)
	l.SetGlobal("markdown")
	// json
	l.CreateTable(0, 2)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "encode", Function: jsonEncode},
		{Name: "decode", Function: jsonDecode},
	}, 0)
	l.SetGlobal("json")
	// log
	l.CreateTable(0, 4)
	lua.SetFunctions(l, []lua.RegistryFunction{
		{Name: "debug", Function: e.makeLogFn(zerolog.DebugLevel)},
		{Name: "info", Function: e.makeLogFn(zerolog.InfoLevel)},
		{Name: "warn", Function: e.makeLogFn(zerolog.WarnLevel)},
		{Name: "error", Function: e.makeLogFn(zerolog.ErrorLevel)},
	}, 0)
	l.SetGlobal("log")
}

func (e *Engine) makeLogFn(level zerolog.Level) lua.Function {
	return func(l *lua.State) int {
		parts := make([]string, 0, l.Top())
		for i := 1; i <= l.Top(); i++ {
			if s, ok := l.ToString(i); ok {
				parts = append(parts, s)
			} else {
				parts = append(parts, l.TypeOf(i).String())
			}
		}
		e.log.WithLevel(level).Msg(strings.Join(parts, " "))
		return 0
	}
}
