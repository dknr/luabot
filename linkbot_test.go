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

	calls       int
	lastURL     string
	lastAllow   []string
	lastHeaders map[string]string
}

func (s *stubHTTP) get(l *lua.State) int {
	s.calls++
	s.lastURL = lua.CheckString(l, 1)
	if l.IsTable(2) {
		if getTableField(l, 2, "allow_hosts") {
			s.lastAllow = stringSliceFromTable(l, -1)
			l.Pop(1)
		}
		if getTableField(l, 2, "headers") {
			s.lastHeaders = map[string]string{}
			l.PushNil()
			for l.Next(-2) {
				if k, ok := l.ToString(-2); ok {
					if v, ok := l.ToString(-1); ok {
						s.lastHeaders[k] = v
					}
				}
				l.Pop(1)
			}
			l.Pop(1) // headers table
		}
	}
	if strings.Contains(s.lastURL, ".png") || strings.Contains(s.lastURL, "pbs.twimg") || strings.Contains(s.lastURL, "i.ytimg.com") || strings.Contains(s.lastURL, "cdninstagram.com") {
		// Image fetch: return fake bytes so prepare_image can upload them.
		l.CreateTable(0, 4)
		pushIntField(l, -1, "status", 200)
		pushStringField(l, -1, "final_url", s.lastURL)
		pushStringField(l, -1, "body", "FAKE-IMAGE-BYTES")
		l.PushString("headers")
		l.CreateTable(0, 0)
		l.SetTable(-3)
		return 1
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

	uploadOK     bool // false by default: prepare_image falls back to hotlink
	dimsW, dimsH int  // image.dimensions result; 0 means undecodable
	uploads      []uploadCall
	images       []imageCall
}

type uploadCall struct {
	filename, ctype string
	bytes           int
}

type imageCall struct {
	mxc, filename, ctype string
}

func (s *stubBot) upload(l *lua.State) int {
	data, _ := l.ToString(1)
	s.uploads = append(s.uploads, uploadCall{lua.CheckString(l, 2), lua.CheckString(l, 3), len(data)})
	if !s.uploadOK {
		l.PushNil()
		l.PushString("upload disabled in stub")
		return 2
	}
	l.PushString("mxc://example.org/embedded")
	return 1
}

// resize is an identity stub: return the input bytes as JPEG.
func (s *stubBot) resize(l *lua.State) int {
	data, _ := l.ToString(1)
	l.PushString(data)
	l.PushString("image/jpeg")
	return 2
}

func (s *stubBot) dimensions(l *lua.State) int {
	if s.dimsW <= 0 || s.dimsH <= 0 {
		l.PushNil()
		l.PushString("undecodable")
		return 2
	}
	l.CreateTable(0, 2)
	pushIntField(l, -1, "width", s.dimsW)
	pushIntField(l, -1, "height", s.dimsH)
	return 1
}

func (s *stubBot) sendImage(l *lua.State) int {
	s.images = append(s.images, imageCall{lua.CheckString(l, 2), lua.CheckString(l, 3), lua.CheckString(l, 4)})
	l.PushBoolean(true)
	return 1
}

func (s *stubBot) reply(l *lua.State) int {
	s.calls++
	s.lastBody, _ = getStringField(l, 2, "body")
	s.lastFormatted, _ = getStringField(l, 2, "formatted_body")
	s.lastFormat, _ = getStringField(l, 2, "format")
	s.lastMsgType, _ = getStringField(l, 2, "msg_type")
	return 0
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
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent("check out https://github.com/foo/bar")
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if httpStub.calls != 2 {
		t.Fatalf("http.get calls = %d, want 2 (page + image)", httpStub.calls)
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
	if !strings.Contains(botStub.lastFormatted, `<img src="https://github.com/img.png" height="320">`) {
		t.Errorf("formatted_body missing og:image: %q", botStub.lastFormatted)
	}
	if got := httpStub.lastHeaders["User-Agent"]; got != "Discordbot/2.0" {
		t.Errorf("User-Agent = %q, want Discordbot/2.0", got)
	}
	if botStub.lastFormat != "html" || botStub.lastMsgType != "notice" {
		t.Errorf("format=%q msg_type=%q, want html/notice", botStub.lastFormat, botStub.lastMsgType)
	}
}

// X fixture mirrors a real fetch with the Discordbot UA: og:title is just
// the author, og:description carries the tweet text, og:image the photo.
// Previously (generic UA) X served no og:* tags at all, so the preview
// degenerated to the bare URL.
const xFixture = `<html><head>
<meta property="og:site_name" content="X (formerly Twitter)"/>
<meta property="og:title" content="Barack Obama (@BarackObama) on X"/>
<meta property="og:description" content="&quot;No one is born hating another person because of the color of his skin or his background or his religion...&quot;"/>
<meta property="og:image" content="https://pbs.twimg.com/media/DHEXH7RV0AAUwKj?format=webp&amp;name=large"/>
<meta property="og:image:width" content="1200"/>
<meta property="og:image:height" content="630"/>
<meta property="og:url" content="https://x.com/BarackObama/status/896523232098078720"/>
<meta property="article:published_time" content="2022-07-11T22:23:10.000Z"/>
</head></html>`

func TestLinkbotXPreview(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://x.com/BarackObama/status/896523232098078720?s=20&t=abc"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: xFixture}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastFormatted, `<a href="https://x.com/BarackObama/status/896523232098078720">Barack Obama (@BarackObama) on X</a>`) {
		t.Errorf("formatted_body missing title link (tracking stripped): %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<blockquote>&quot;No one is born hating another person because of the color of his skin or his background or his religion...&quot;</blockquote>`) {
		t.Errorf("formatted_body missing tweet text blockquote: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<img src="https://pbs.twimg.com/media/DHEXH7RV0AAUwKj?format=webp&amp;name=large" width="400" height="210">`) {
		t.Errorf("formatted_body missing og:image: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastBody, "No one is born hating") {
		t.Errorf("plain body missing tweet text: %q", botStub.lastBody)
	}
	if !strings.Contains(botStub.lastFormatted, `<small>2022-07-11 15:23 MST</small>`) {
		t.Errorf("formatted_body missing timestamp: %q", botStub.lastFormatted)
	}
	// Timestamp sits directly after the title, before the description.
	titleIdx := strings.Index(botStub.lastFormatted, "Barack Obama")
	timeIdx := strings.Index(botStub.lastFormatted, "2022-07-11 15:23 MST")
	descIdx := strings.Index(botStub.lastFormatted, "No one is born hating")
	if titleIdx < 0 || timeIdx < 0 || descIdx < 0 || !(titleIdx < timeIdx && timeIdx < descIdx) {
		t.Errorf("timestamp not between title and description: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastBody, "2022-07-11 15:23 MST") {
		t.Errorf("plain body missing timestamp: %q", botStub.lastBody)
	}
}

func TestLinkbotNumericEntities(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	// X serves numeric entities (&#x27;, &#8212;) in og:description.
	httpStub := &stubHTTP{status: 200, finalURL: "https://x.com/user/status/1", body: `<meta property="og:title" content="T"><meta property="og:description" content="It&#x27;s a &#8212; test">`}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent("https://x.com/user/status/1")
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastBody, "It's a \u2014 test") {
		t.Errorf("plain body missing decoded entities: %q", botStub.lastBody)
	}
	if strings.Contains(botStub.lastBody, "&#") {
		t.Errorf("plain body still contains numeric entities: %q", botStub.lastBody)
	}
}

func TestLinkbotEmbedsImage(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://x.com/BarackObama/status/896523232098078720?s=20&t=abc"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: xFixture}
	botStub := &stubBot{uploadOK: true, dimsW: 1200, dimsH: 630}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastFormatted, `<img src="mxc://example.org/embedded" width="400" height="210">`) {
		t.Errorf("formatted_body should embed the uploaded image inline: %q", botStub.lastFormatted)
	}
	if strings.Contains(botStub.lastFormatted, "pbs.twimg") {
		t.Errorf("embedded image should not also hotlink: %q", botStub.lastFormatted)
	}
	if httpStub.calls != 2 {
		t.Errorf("http.get calls = %d, want 2 (page + image)", httpStub.calls)
	}
	// The filename follows the resized bytes' content type (stub reports
	// image/jpeg), not the URL's .webp extension.
	if len(botStub.uploads) != 1 || botStub.uploads[0].filename != "image.jpg" || botStub.uploads[0].ctype != "image/jpeg" {
		t.Errorf("uploads = %+v, want one image.jpg image/jpeg", botStub.uploads)
	}
	if len(botStub.images) != 0 {
		t.Errorf("bot.send_image calls = %d, want 0 (single message)", len(botStub.images))
	}
}

const ytFixture = `<html><head>
<meta property="og:title" content="Rick Astley - Never Gonna Give You Up (Official Video) (4K Remaster)"/>
<meta property="og:description" content="The official video for “Never Gonna Give You Up” by Rick Astley. ..."/>
<meta property="og:image" content="https://i.ytimg.com/vi/dQw4w9WgXcQ/maxresdefault.jpg"/>
<meta property="og:image:width" content="1280"/>
<meta property="og:image:height" content="720"/>
<meta property="og:url" content="https://www.youtube.com/watch?v=dQw4w9WgXcQ&amp;list=RDdQw4w9WgXcQ"/>
</head><body><script>{"uploadDate":"2009-10-24T23:57:33-07:00","lengthSeconds":"213"}</script></body></html>`

func TestLinkbotYouTubePreview(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=RDdQw4w9WgXcQ"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: ytFixture}
	botStub := &stubBot{uploadOK: true}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	// list= stripped from the link, uploadDate (-07:00) shown as MST, duration from lengthSeconds.
	if !strings.Contains(botStub.lastFormatted, `<a href="https://www.youtube.com/watch?v=dQw4w9WgXcQ">`) {
		t.Errorf("formatted_body missing cleaned watch link: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<small>2009-10-24 23:57 MST · 3:33</small>`) {
		t.Errorf("formatted_body missing timestamp/duration line: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<img src="mxc://example.org/embedded" width="400" height="225">`) {
		t.Errorf("formatted_body missing embedded thumbnail: %q", botStub.lastFormatted)
	}
	if len(botStub.uploads) != 1 || botStub.uploads[0].filename != "image.jpg" {
		t.Errorf("uploads = %+v, want one image.jpg", botStub.uploads)
	}
}

const igFixture = `<html><head>
<meta property="og:title" content="Inpreda Motofoni on Instagram" />
<meta property="og:image" content="https://scontent-phx1-1.cdninstagram.com/v/t51.71878-15/491422398_911004754430561_8907700495730678352_n.jpg?stp=c0.624.1080.240a_cmp1_dst-jpg_e35_s400x320_tt6&amp;_nc_cat=110&amp;oh=00_AQbgEQhTJ_IkJh2wQbfGwP8AjwihU1Y-28VVeh33DM7I4w&amp;oe=6B3B6D43" />
<meta property="og:url" content="https://www.instagram.com/motofoni/reel/CiF2gszIIRl/" />
<meta property="og:description" content="BMW R1200GS /Adv accessories" />
</head></html>`

func TestLinkbotInstagramPreview(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://www.instagram.com/motofoni/reel/CiF2gszIIRl/"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: igFixture}
	botStub := &stubBot{uploadOK: true, dimsW: 400, dimsH: 500}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastFormatted, `<a href="https://www.instagram.com/motofoni/reel/CiF2gszIIRl/">Inpreda Motofoni on Instagram</a>`) {
		t.Errorf("formatted_body missing title link: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<blockquote>BMW R1200GS /Adv accessories</blockquote>`) {
		t.Errorf("formatted_body missing caption: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<img src="mxc://example.org/embedded" width="256" height="320">`) {
		t.Errorf("formatted_body missing embedded image: %q", botStub.lastFormatted)
	}
	if len(botStub.uploads) != 1 || botStub.uploads[0].filename != "image.jpg" {
		t.Errorf("uploads = %+v, want one image.jpg", botStub.uploads)
	}
}

const hnFixture = `<html><head><title>Show HN: Hacker News archive (47M+ items, 11.6GB) as Parquet, updated every 5m | Hacker News</title></head><body>
<table class="fatitem" border="0"><tr class="athing submission" id="47378781">
<td class="title"><span class="titleline"><a href="https://huggingface.co/datasets/open-index/hacker-news">Show HN: Hacker News archive (47M+ items, 11.6GB) as Parquet, updated every 5m</a><span class="sitebit comhead"> (<a href="from?site=huggingface.co"><span class="sitestr">huggingface.co</span></a>)</span></span></td></tr>
<tr><td class="subtext"><span class="subline"><span class="score" id="score_47378781">408 points</span> by <a href="user?id=tamnd">tamnd</a> <span class="age" title="2026-03-14T17:12:03"><a href="item?id=47378781">9 months ago</a></span> | <a href="item?id=47378781">167&nbsp;comments</a></span></td></tr></table></body></html>`

func TestLinkbotHackerNewsPreview(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	link := "https://news.ycombinator.com/item?id=47378781"
	httpStub := &stubHTTP{status: 200, finalURL: link, body: hnFixture}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

	evt := makeMessageEvent(link)
	e.track(evt)
	e.dispatch(ss, "_message_handlers", context.Background(), evt)
	e.untrack(evt)

	if botStub.calls != 1 {
		t.Fatalf("bot.reply calls = %d, want 1", botStub.calls)
	}
	if !strings.Contains(botStub.lastFormatted, `<a href="https://huggingface.co/datasets/open-index/hacker-news">Show HN: Hacker News archive (47M+ items, 11.6GB) as Parquet, updated every 5m</a>`) {
		t.Errorf("formatted_body missing title link: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<small>2026-03-14 10:12 MST</small>`) {
		t.Errorf("formatted_body missing MST timestamp: %q", botStub.lastFormatted)
	}
	if !strings.Contains(botStub.lastFormatted, `<blockquote>huggingface.co · 408 points by tamnd · 167 comments</blockquote>`) {
		t.Errorf("formatted_body missing score/author/comments: %q", botStub.lastFormatted)
	}
	if len(botStub.uploads) != 0 {
		t.Errorf("HN previews should not embed an image, got %v", botStub.uploads)
	}
}

func TestLinkbotSkipsDisallowed(t *testing.T) {
	e := testEngine()
	ss := loadLinkbot(t, e)
	httpStub := &stubHTTP{status: 200, finalURL: "https://evil.com/x", body: ogFixture}
	botStub := &stubBot{}
	overrideFn(ss.l, "http", "get", httpStub.get)
	overrideFn(ss.l, "bot", "reply", botStub.reply)
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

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
	overrideFn(ss.l, "bot", "upload", botStub.upload)
	overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
	overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
	overrideFn(ss.l, "image", "resize", botStub.resize)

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
			overrideFn(ss.l, "bot", "upload", botStub.upload)
			overrideFn(ss.l, "bot", "send_image", botStub.sendImage)
			overrideFn(ss.l, "image", "dimensions", botStub.dimensions)
			overrideFn(ss.l, "image", "resize", botStub.resize)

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
