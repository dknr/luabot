package main

// Live latency benchmark for gork.lua against the real LLM endpoint.
// Gated behind GORK_BENCH=1 (needs the server and ~/memes). Run with:
//
//	GORK_BENCH=1 go test -tags goolm -run TestGorkBench -v -timeout 20m .
//
// Scripted conversation: 50 text messages + 12 images, in three phases:
// A: text only (baseline), B: image then mention, repeated 12x,
// C: text with up to 3 image entries resident in history.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	lua "github.com/Shopify/go-lua"
)

type benchSender struct {
	mu    sync.Mutex
	sends []time.Time
	lat   []time.Duration
}

func (s *benchSender) send(l *lua.State) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends = append(s.sends, time.Now())
	l.PushString("$bench-send")
	return 1
}
func (s *benchSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sends)
}

type benchDownload struct {
	mu    sync.Mutex
	paths []string
	calls int
	lat   []time.Duration
}

func (d *benchDownload) download(l *lua.State) int {
	start := time.Now()
	d.mu.Lock()
	path := d.paths[d.calls%len(d.paths)]
	d.calls++
	d.mu.Unlock()
	data, err := os.ReadFile(path)
	lat := time.Since(start)
	d.mu.Lock()
	d.lat = append(d.lat, lat)
	d.mu.Unlock()
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	ct := "image/jpeg"
	if strings.HasSuffix(strings.ToLower(path), ".png") {
		ct = "image/png"
	} else if strings.HasSuffix(strings.ToLower(path), ".gif") {
		ct = "image/gif"
	}
	l.PushString(string(data))
	l.PushString(ct)
	return 2
}
func (d *benchDownload) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

type postCall struct {
	latency      time.Duration
	status       int
	promptTokens int
	totalTokens  int
}

type recordingPost struct {
	ss    *scriptState
	mu    sync.Mutex
	calls []postCall
}

func (r *recordingPost) post(l *lua.State) int {
	start := time.Now()
	n := r.ss.httpPost(l)
	pc := postCall{latency: time.Since(start)}
	if n == 1 {
		if st, ok := getNumberField(l, -1, "status"); ok {
			pc.status = int(st)
		}
		if body, ok := getStringField(l, -1, "body"); ok {
			var d struct {
				Usage struct {
					PromptTokens int `json:"prompt_tokens"`
					TotalTokens  int `json:"total_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal([]byte(body), &d) == nil {
				pc.promptTokens, pc.totalTokens = d.Usage.PromptTokens, d.Usage.TotalTokens
			}
		}
	}
	r.mu.Lock()
	r.calls = append(r.calls, pc)
	r.mu.Unlock()
	return n
}

func benchWaitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func stats(name string, durs []time.Duration) {
	if len(durs) == 0 {
		return
	}
	s := append([]time.Duration(nil), durs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	t_med := s[len(s)/2]
	if len(s)%2 == 0 {
		t_med = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	println(name, "n=", len(s),
		"mean=", int((sum / time.Duration(len(s))).Milliseconds()), "ms",
		"median=", int(t_med.Milliseconds()), "ms",
		"min=", int(s[0].Milliseconds()), "ms",
		"max=", int(s[len(s)-1].Milliseconds()), "ms")
}

func TestGorkBench(t *testing.T) {
	if os.Getenv("GORK_BENCH") == "" {
		t.Skip("set GORK_BENCH=1 to run the live latency benchmark")
	}
	entries, err := os.ReadDir("/home/dknr/memes")
	if err != nil {
		t.Skip("no meme corpus")
	}
	var paths []string
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".gif" {
			paths = append(paths, filepath.Join("/home/dknr/memes", e.Name()))
		}
	}
	sort.Strings(paths)
	if len(paths) < 12 {
		t.Skip("meme corpus too small")
	}
	// Pick 12 spread across the corpus (deterministic).
	pick := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		pick = append(pick, paths[i*len(paths)/12])
	}

	e := testEngine()
	section := gorkSection()
	section["llm"].(map[string]interface{})["base_url"] = "http://192.168.1.2:8000/v1"
	section["llm"].(map[string]interface{})["model"] = "Muse Glimmer 1.5 30B NVFP4"
	section["llm"].(map[string]interface{})["history_timeout"] = "1h"
	ss := loadGork(t, e, section)

	sender := &benchSender{}
	down := &benchDownload{paths: pick}
	rec := &recordingPost{ss: ss}
	overrideFn(ss.l, "bot", "send", sender.send)
	overrideFn(ss.l, "bot", "typing", func(l *lua.State) int { return 0 })
	overrideFn(ss.l, "bot", "download", down.download)
	overrideFn(ss.l, "http", "post", rec.post)

	questions := []string{
		"@gork what do you think of this?",
		"@gork explain that.",
		"@gork why?",
		"@gork tell me more.",
		"@gork rate this.",
		"@gork what is this about?",
	}
	chatter := []string{
		"lol", "nice one", "anyone awake?", "that was great",
		"checking in", "brb", "hmm", "interesting",
	}
	ts := int64(1000)
	next := func() int64 { ts += 1000; return ts }

	mention := func(q string) time.Duration {
		before := sender.count()
		t0 := time.Now()
		dispatchGork(e, ss, gorkEvent(q, "", next()))
		benchWaitFor(t, "mention send", 150*time.Second, func() bool { return sender.count() > before })
		return time.Since(t0)
	}
	say := func(text string) { dispatchGork(e, ss, gorkEvent(text, "", next())) }

	// Phase A: text only. 10 chatter + 10 mentions (0 images in history).
	var baseline []time.Duration
	for i := 0; i < 10; i++ {
		say(chatter[i%len(chatter)])
	}
	for i := 0; i < 10; i++ {
		baseline = append(baseline, mention(questions[i%len(questions)]))
	}

	// Phase B: 12 x (image, then mention). Image entries accumulate to the
	// cap of 3; the first three answers see 1, 2, 3 images in context.
	var imageAnswers []time.Duration
	for i := 0; i < 12; i++ {
		before := down.count()
		t0 := time.Now()
		dispatchGork(e, ss, gorkImageEvent("", next()))
		benchWaitFor(t, "image download", 30*time.Second, func() bool { return down.count() > before })
		_ = t0
		imageAnswers = append(imageAnswers, mention("@gork what is this?"))
	}

	// Phase C: 18 text messages (9 chatter, 9 mentions) with 3 images resident.
	var steady []time.Duration
	for i := 0; i < 18; i++ {
		if i%2 == 0 {
			say(chatter[i%len(chatter)])
		} else {
			steady = append(steady, mention(questions[i%len(questions)]))
		}
	}

	println("=== gork latency (dispatch -> bot.send) ===")
	stats("A text-only mentions (0 images)", baseline)
	stats("B image+mention (images 1..3 then capped)", imageAnswers)
	for i, d := range imageAnswers {
		println("  B", i+1, "images-resident", int(d.Seconds()), "s")
	}
	stats("C mentions (3 images resident)", steady)
	if len(down.lat) > 0 {
		stats("download stub (local file read)", down.lat)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	println("=== LLM requests ===")
	for i, c := range rec.calls {
		println(i+1, "status", c.status, "prompt_tokens", c.promptTokens,
			"total_tokens", c.totalTokens, "llm_latency", int(c.latency.Seconds()), "s")
	}
}
