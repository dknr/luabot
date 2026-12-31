package main

import (
	lua "github.com/Shopify/go-lua"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const deferQueueSize = 100

// deferredJob is one unit of work queued by bot.defer. key indexes the Lua
// function in the _luabot_defer_fns registry table; evt, when set, is pinned
// in the dispatch registry until the job finishes.
type deferredJob struct {
	key int
	evt *event.Event
}

// bot.defer(fn [, evt]) queues fn to run later on this script's single
// worker, serialized with all other deferred work and with event dispatch,
// so slow work (LLM calls, multi-minute fetches) does not stall the sync
// loop. Passing evt pins the event until the job finishes, so bot.reply and
// bot.send_image can still find it. Returns true, or nil, err when the
// queue is full.
func (ss *scriptState) botDefer(l *lua.State) int {
	if !l.IsFunction(1) {
		lua.Errorf(l, "bot.defer expects (function [, event table])")
	}
	var job deferredJob
	if !l.IsNoneOrNil(2) {
		if !l.IsTable(2) {
			lua.Errorf(l, "bot.defer: second argument must be an event table")
		}
		idStr, ok := getStringField(l, 2, "id")
		if !ok {
			lua.Errorf(l, "bot.defer: event table has no id")
		}
		evt, ok := ss.engine.lookup(id.EventID(idStr))
		if !ok {
			lua.Errorf(l, "bot.defer: unknown or expired event id %q", idStr)
		}
		job.evt = evt
		ss.engine.track(evt) // pin until the job runs
	}
	if ss.jobs == nil {
		ss.jobs = make(chan deferredJob, deferQueueSize)
		go ss.runJobs()
	}
	// Park the function in a registry table keyed by a serial number so the
	// worker can retrieve it after this call returns. botDefer only runs
	// under ss.mu (dispatch), so deferNext needs no extra guard.
	ss.deferNext++
	l.Global("_luabot_defer_fns")
	l.PushValue(1)
	l.RawSetInt(-2, ss.deferNext)
	l.Pop(1)
	job.key = ss.deferNext
	select {
	case ss.jobs <- job:
		l.PushBoolean(true)
		return 1
	default:
		// Queue full: drop the job, unpark the function, release the pin.
		l.Global("_luabot_defer_fns")
		l.PushNil()
		l.RawSetInt(-2, job.key)
		l.Pop(1)
		if job.evt != nil {
			ss.engine.untrack(job.evt)
		}
		l.PushNil()
		l.PushString("deferred queue full")
		return 2
	}
}

func (ss *scriptState) runJobs() {
	for job := range ss.jobs {
		ss.mu.Lock()
		l := ss.l
		l.Global("_luabot_defer_fns")
		l.RawGetInt(-1, job.key)
		if l.IsFunction(-1) {
			if err := l.ProtectedCall(0, 0, 0); err != nil {
				msg, _ := l.ToString(-1)
				l.Pop(1)
				ss.engine.log.Error().Str("script", ss.name).Str("error", msg).
					Msg("Deferred Lua function failed")
			}
			l.PushNil()
			l.RawSetInt(-2, job.key)
		}
		l.Pop(1) // registry table (and the function, if it was not one)
		ss.mu.Unlock()
		if job.evt != nil {
			ss.engine.untrack(job.evt)
		}
	}
}
