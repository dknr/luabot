package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	lua "github.com/Shopify/go-lua"
)

const (
	defaultHTTPTimeout = 10 * time.Second
	defaultMaxBody     = 5 << 20 // 5 MiB
	maxRedirects       = 5
)

// hostAllowed reports whether host matches an entry in allowed, exactly or
// as a subdomain (www.github.com matches github.com). Ports are ignored.
func hostAllowed(host string, allowed []string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	for _, d := range allowed {
		d = strings.ToLower(d)
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// httpOpts is the parsed form of the opts table accepted by http.get and
// http.post (argument 3).
type httpOpts struct {
	timeout    time.Duration
	maxBytes   int64
	allowHosts []string
	headers    http.Header
}

func parseHTTPOpts(l *lua.State, name string, optsIndex int) httpOpts {
	o := httpOpts{timeout: defaultHTTPTimeout, maxBytes: defaultMaxBody}
	if l.IsNoneOrNil(optsIndex) {
		return o
	}
	if !l.IsTable(optsIndex) {
		lua.Errorf(l, "%s: opts must be a table", name)
	}
	if secs, ok := getNumberField(l, optsIndex, "timeout"); ok && secs > 0 {
		o.timeout = time.Duration(secs * float64(time.Second))
	}
	if mb, ok := getNumberField(l, optsIndex, "max_bytes"); ok && mb > 0 {
		o.maxBytes = int64(mb)
	}
	if getTableField(l, optsIndex, "allow_hosts") {
		o.allowHosts = stringSliceFromTable(l, -1)
		l.Pop(1)
	}
	if getTableField(l, optsIndex, "headers") {
		o.headers = make(http.Header)
		l.PushNil()
		for l.Next(-2) {
			if k, ok := l.ToString(-2); ok {
				if v, ok := l.ToString(-1); ok {
					o.headers.Set(k, v)
				}
			}
			l.Pop(1)
		}
	}
	return o
}

// doHTTP performs one request and pushes {status, final_url, body, headers}
// on success, or nil, err on failure.
func (ss *scriptState) doHTTP(l *lua.State, method, rawURL, bodyStr string, o httpOpts) int {
	var body io.Reader
	if bodyStr != "" {
		body = strings.NewReader(bodyStr)
	}
	req, err := http.NewRequestWithContext(ss.ctxOrBackground(), method, rawURL, body)
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	for k, vs := range o.headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	client := &http.Client{
		Timeout: o.timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("too many redirects")
			}
			if len(o.allowHosts) > 0 && !hostAllowed(req.URL.Host, o.allowHosts) {
				return fmt.Errorf("redirect to disallowed host %q", req.URL.Host)
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		// Do returns a non-nil resp on redirect-policy errors; its body is
		// already closed. Treat any error as a fetch failure.
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, o.maxBytes+1))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	if int64(len(bodyBytes)) > o.maxBytes {
		l.PushNil()
		l.PushString(fmt.Sprintf("response exceeds max_bytes (%d)", o.maxBytes))
		return 2
	}
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	l.CreateTable(0, 4)
	pushIntField(l, -1, "status", resp.StatusCode)
	pushStringField(l, -1, "final_url", finalURL)
	pushStringField(l, -1, "body", string(bodyBytes))
	l.PushString("headers")
	l.CreateTable(0, len(resp.Header))
	for k, vs := range resp.Header {
		if len(vs) > 0 {
			pushStringField(l, -1, k, vs[0])
		}
	}
	l.SetTable(-3)
	return 1
}

// http.get(url [, opts]) -> {status, final_url, body, headers} | nil, err
// opts: timeout (seconds), max_bytes, allow_hosts (array of hosts; redirects
// to other hosts are rejected), headers (table of name -> value).
func (ss *scriptState) httpGet(l *lua.State) int {
	return ss.doHTTP(l, http.MethodGet, lua.CheckString(l, 1), "", parseHTTPOpts(l, "http.get", 2))
}

// http.post(url, body [, opts]) -> same as http.get. The body is sent as-is;
// callers set Content-Type via opts.headers.
func (ss *scriptState) httpPost(l *lua.State) int {
	return ss.doHTTP(l, http.MethodPost, lua.CheckString(l, 1), lua.CheckString(l, 2), parseHTTPOpts(l, "http.post", 3))
}
