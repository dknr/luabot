package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	lua "github.com/Shopify/go-lua"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const testBotUser = "@luabot:example.org"

type stubJoin struct {
	joined []id.RoomID
}

func (s *stubJoin) join(l *lua.State) int {
	s.joined = append(s.joined, id.RoomID(lua.CheckString(l, 1)))
	return 0
}

// makeMemberEvent builds a parsed m.room.member event.
func makeMemberEvent(t *testing.T, sender id.UserID, stateKey, membership string) *event.Event {
	t.Helper()
	raw, _ := json.Marshal(map[string]interface{}{"membership": membership})
	evt := &event.Event{
		Sender:  sender,
		Type:    event.StateMember,
		ID:      id.EventID("$invite1"),
		RoomID:  id.RoomID("!room:example.org"),
		Content: event.Content{VeryRaw: raw},
	}
	evt.StateKey = &stateKey
	if err := evt.Content.ParseRaw(event.StateMember); err != nil {
		t.Fatal(err)
	}
	return evt
}

func loadJoin(t *testing.T, e *Engine) (*scriptState, *stubJoin) {
	t.Helper()
	e.SetScriptConfig(map[string]map[string]interface{}{
		"join": {"whitelist": []interface{}{"@dknr:caos.one"}},
	})
	data, err := os.ReadFile("scripts/join.lua")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := e.newScriptStateFromBytes("scripts/join.lua", data)
	if err != nil {
		t.Fatal(err)
	}
	join := &stubJoin{}
	overrideFn(ss.l, "bot", "join", join.join)
	loadLua(t, ss.l, `bot.user_id = "`+testBotUser+`"`)
	return ss, join
}

func dispatchEvent(t *testing.T, e *Engine, ss *scriptState, evt *event.Event) {
	t.Helper()
	e.track(evt)
	e.dispatch(ss, "_event_handlers", context.Background(), evt)
	e.untrack(evt)
}

func TestJoinAcceptsWhitelistedInvite(t *testing.T) {
	e := testEngine()
	ss, join := loadJoin(t, e)
	dispatchEvent(t, e, ss, makeMemberEvent(t, "@dknr:caos.one", testBotUser, "invite"))
	if len(join.joined) != 1 || join.joined[0] != "!room:example.org" {
		t.Fatalf("joined = %v, want [!room:example.org]", join.joined)
	}
}

func TestJoinIgnoresUnlistedInviter(t *testing.T) {
	e := testEngine()
	ss, join := loadJoin(t, e)
	dispatchEvent(t, e, ss, makeMemberEvent(t, "@stranger:example.org", testBotUser, "invite"))
	if len(join.joined) != 0 {
		t.Fatalf("joined = %v, want none", join.joined)
	}
}

func TestJoinNoWhitelistJoinsNothing(t *testing.T) {
	e := testEngine() // no scriptConfig set: config.whitelist is absent
	data, err := os.ReadFile("scripts/join.lua")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := e.newScriptStateFromBytes("scripts/join.lua", data)
	if err != nil {
		t.Fatal(err)
	}
	join := &stubJoin{}
	overrideFn(ss.l, "bot", "join", join.join)
	loadLua(t, ss.l, `bot.user_id = "`+testBotUser+`"`)
	dispatchEvent(t, e, ss, makeMemberEvent(t, "@dknr:caos.one", testBotUser, "invite"))
	if len(join.joined) != 0 {
		t.Fatalf("joined = %v, want none without a whitelist", join.joined)
	}
}

func TestJoinIgnoresNonInviteAndOtherInvitee(t *testing.T) {
	e := testEngine()
	ss, join := loadJoin(t, e)
	// Already a member, not an invite.
	dispatchEvent(t, e, ss, makeMemberEvent(t, "@dknr:caos.one", testBotUser, "join"))
	// Invite addressed to somebody else.
	dispatchEvent(t, e, ss, makeMemberEvent(t, "@dknr:caos.one", "@other:example.org", "invite"))
	// A plain message is not a member event.
	dispatchEvent(t, e, ss, makeMessageEvent("hello"))

	if len(join.joined) != 0 {
		t.Fatalf("joined = %v, want none", join.joined)
	}
}
