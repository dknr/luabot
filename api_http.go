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

// http.get(url [, opts]) -> {status, final_url, body, headers} | nil, err
// opts: timeout (seconds), max_bytes, allow_hosts (array of hosts; redirects
// to other hosts are rejected), headers (table of name -> value).
func (ss *scriptState) httpGet(l *lua.State) int {
	rawURL := lua.CheckString(l, 1)
	timeout := defaultHTTPTimeout
	maxBytes := int64(defaultMaxBody)
	var allowHosts []string
	var headers http.Header
	if !l.IsNoneOrNil(2) {
		if !l.IsTable(2) {
			lua.Errorf(l, "http.get: opts must be a table")
		}
		if secs, ok := getNumberField(l, 2, "timeout"); ok && secs > 0 {
			timeout = time.Duration(secs * float64(time.Second))
		}
		if mb, ok := getNumberField(l, 2, "max_bytes"); ok && mb > 0 {
			maxBytes = int64(mb)
		}
		if getTableField(l, 2, "allow_hosts") {
			allowHosts = stringSliceFromTable(l, -1)
			l.Pop(1)
		}
		if getTableField(l, 2, "headers") {
			headers = make(http.Header)
			l.PushNil()
			for l.Next(-2) {
				if k, ok := l.ToString(-2); ok {
					if v, ok := l.ToString(-1); ok {
						headers.Set(k, v)
					}
				}
				l.Pop(1)
			}
		}
	}
	req, err := http.NewRequestWithContext(ss.ctxOrBackground(), http.MethodGet, rawURL, nil)
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("too many redirects")
			}
			if len(allowHosts) > 0 && !hostAllowed(req.URL.Host, allowHosts) {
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		l.PushNil()
		l.PushString(err.Error())
		return 2
	}
	if int64(len(body)) > maxBytes {
		l.PushNil()
		l.PushString(fmt.Sprintf("response exceeds max_bytes (%d)", maxBytes))
		return 2
	}
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	l.CreateTable(0, 4)
	pushIntField(l, -1, "status", resp.StatusCode)
	pushStringField(l, -1, "final_url", finalURL)
	pushStringField(l, -1, "body", string(body))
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
