package main

import (
	"context"
	"strings"
	"testing"
)

func TestTimestampBoundaries(t *testing.T) {
	cases := []struct{ published, want string }{
		{"2022-07-11T22:23:10.000Z", "2022-07-11 15:23 MST"},
		{"2022-01-01T02:00:00Z", "2021-12-31 19:00 MST"}, // year rollover
		{"2022-03-01T03:00:00Z", "2022-02-28 20:00 MST"}, // non-leap month rollover
		{"2024-03-01T03:00:00Z", "2024-02-29 20:00 MST"}, // leap year
		{"2022-07-11 22:23", "2022-07-11 22:23"},         // non-ISO passes through
	}
	for _, tc := range cases {
		e := testEngine()
		ss := loadLinkbot(t, e)
		httpStub := &stubHTTP{status: 200, finalURL: "https://x.com/u/status/1",
			body: `<meta property="og:title" content="T"><meta property="article:published_time" content="` + tc.published + `">`}
		botStub := &stubBot{}
		overrideFn(ss.l, "http", "get", httpStub.get)
		overrideFn(ss.l, "bot", "reply", botStub.reply)
		overrideFn(ss.l, "bot", "upload", botStub.upload)
		overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
		evt := makeMessageEvent("https://x.com/u/status/1")
		e.track(evt)
		e.dispatch(ss, "_message_handlers", context.Background(), evt)
		e.untrack(evt)
		if botStub.calls != 1 || !containsLines(botStub.lastBody, tc.want) {
			t.Errorf("published %q -> body %q, want line %q", tc.published, botStub.lastBody, tc.want)
		}
	}
}

func containsLines(body, want string) bool {
	for _, line := range strings.Split(body, "\n") {
		if line == want {
			return true
		}
	}
	return false
}
