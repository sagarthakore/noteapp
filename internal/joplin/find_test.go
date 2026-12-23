package joplin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCandidates(t *testing.T) {
	for in, want := range map[string][]string{
		"notes.example.com":                     {"https://notes.example.com"},
		" https://notes.example.com/login ":     {"https://notes.example.com"},
		"HTTP://notes.example.com:22300/":       {"http://notes.example.com:22300"},
		"https://example.com/joplin/home?x=1#y": {"https://example.com/joplin"},
		"192.168.1.10:22300":                    {"https://192.168.1.10:22300", "http://192.168.1.10:22300"},
		"nas:22300":                             {"https://nas:22300", "http://nas:22300"},
		"notes.home.lan":                        {"https://notes.home.lan", "http://notes.home.lan"},
		"100.101.102.103":                       {"https://100.101.102.103", "http://100.101.102.103"},
		"[::1]:22300":                           {"https://[::1]:22300", "http://[::1]:22300"},
		"8.8.8.8":                               {"https://8.8.8.8"},
		"":                                      nil,
		"https://":                              nil,
		"ftp://nas":                             nil,
		"me@example.com":                        nil,
	} {
		if got := candidates(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestFind(t *testing.T) {
	pong := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-API-AUTH") != "" {
			t.Errorf("finding the server sent %s %v", r.Method, r.Header)
		}
		if r.URL.Path != "/api/ping" {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","message":"Joplin Server is running"}`)
	}
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = io.WriteString(w, body) }
	}
	plain, secure := httptest.NewServer(http.HandlerFunc(pong)), httptest.NewTLSServer(http.HandlerFunc(pong))
	website, moved := httptest.NewServer(reply(200, "<html>hello")), httptest.NewServer(reply(404, "Invalid origin: http://x"))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secure.URL+r.URL.Path, http.StatusMovedPermanently)
	}))
	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	gone := httptest.NewServer(nil)
	gone.Close()
	for _, s := range []*httptest.Server{plain, secure, website, moved, up, down} {
		defer s.Close()
	}
	bare := func(s *httptest.Server) string { _, h, _ := strings.Cut(s.URL, "://"); return h }

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, c := range []struct {
		name, address string
		insecure      bool
		want          string
		problem       Problem
	}{
		{"http without a scheme", bare(plain), false, plain.URL, 0},
		{"self-signed, allowed", bare(secure), true, secure.URL, 0},
		{"self-signed", bare(secure), false, "", ProblemCertificate},
		{"redirect to https", up.URL, true, secure.URL, 0},
		{"redirect to http", down.URL, true, "", ProblemOther},
		{"https to an http server", "https://" + bare(plain), false, "", ProblemPlainHTTP},
		{"another website", website.URL, false, "", ProblemNotJoplin},
		{"wrong origin", moved.URL, false, "", ProblemOrigin},
		{"nothing there", gone.URL, false, "", ProblemUnreachable},
	} {
		got, err := Find(ctx, c.address, Options{InsecureSkipVerify: c.insecure})
		if got != c.want || (err == nil) != (c.want != "") || err != nil && Diagnose(err) != c.problem {
			t.Errorf("%s: %q, %v (problem %d)", c.name, got, err, Diagnose(err))
		}
	}
}

func TestLoginProblems(t *testing.T) {
	for body, want := range map[string]Problem{
		`{"error":"Invalid username or password"}`:         ProblemLogin,
		`{"error":"code needed","code":"mfaCodeRequired"}`: ProblemMFA,
		`<html>blocked by a proxy`:                         ProblemNotJoplin,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, body)
		}))
		if err := NewClient(s.URL, "a", "b", Options{}).Login(context.Background()); Diagnose(err) != want {
			t.Errorf("%s: %v is problem %d", body, err, Diagnose(err))
		}
		s.Close()
	}
}
