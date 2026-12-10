package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git-sync/internal/config"
	"git-sync/internal/syncer"
	"github.com/prometheus/client_golang/prometheus"
)

type securityService struct{ calls atomic.Int64 }

func (s *securityService) Status() syncer.Status {
	return syncer.Status{Ready: true, Path: `<script>alert("fixture")</script>`}
}
func (s *securityService) Trigger() bool { s.calls.Add(1); return true }

type blockedStatusService struct{ entered, release chan struct{} }

func (s *blockedStatusService) Status() syncer.Status {
	s.entered <- struct{}{}
	<-s.release
	return syncer.Status{Ready: true}
}
func (s *blockedStatusService) Trigger() bool { return true }

func TestSecurityConcurrentRequestLimitAndRecovery(t *testing.T) {
	s := &blockedStatusService{entered: make(chan struct{}, maxRequests), release: make(chan struct{})}
	h := Handler(config.Config{HTTPToken: "fixture-token"}, s, prometheus.NewRegistry())
	var once sync.Once
	release := func() { once.Do(func() { close(s.release) }) }
	defer release()
	done := make(chan int, maxRequests)
	for range maxRequests {
		go func() {
			r := httptest.NewRequest("GET", "/status", nil)
			r.Header.Set("Authorization", "Bearer fixture-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			done <- w.Code
		}()
	}
	for range maxRequests {
		select {
		case <-s.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("requests did not reach service")
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/livez", nil))
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("overload was not rejected: %d", w.Code)
	}
	release()
	for range maxRequests {
		select {
		case code := <-done:
			if code != 200 {
				t.Fatalf("valid admitted request failed: %d", code)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("admitted request did not finish")
		}
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/livez", nil))
	if w.Code != 200 {
		t.Fatalf("server did not recover: %d", w.Code)
	}
}

func TestSecurityHTTPBoundary(t *testing.T) {
	for _, mode := range []string{"bearer", "basic"} {
		t.Run(mode, func(t *testing.T) {
			s := &securityService{}
			cfg := config.Config{HTTPToken: "fixture-token"}
			if mode == "basic" {
				cfg = config.Config{HTTPUsername: "fixture-user", HTTPPassword: "fixture-password"}
			}
			h := Handler(cfg, s, prometheus.NewRegistry())
			authorize := func(r *http.Request) {
				if mode == "basic" {
					r.SetBasicAuth(cfg.HTTPUsername, cfg.HTTPPassword)
				} else {
					r.Header.Set("Authorization", "Bearer "+cfg.HTTPToken)
				}
			}
			for _, path := range []string{"/status", "/metrics", "/webhook"} {
				for _, auth := range []string{"", "Bearer wrong", "Basic !!!!", "Bearer fixture-token, Bearer wrong"} {
					r := httptest.NewRequest("POST", path, nil)
					if auth != "" {
						r.Header.Set("Authorization", auth)
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					if w.Code != 401 {
						t.Fatalf("%s malformed/missing auth: %d", path, w.Code)
					}
				}
			}
			for _, origin := range []struct{ key, value string }{{"Origin", "https://attacker.invalid"}, {"Origin", "null"}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}} {
				r := httptest.NewRequest("POST", "http://service.invalid/webhook", nil)
				authorize(r)
				r.Header.Set(origin.key, origin.value)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 403 {
					t.Errorf("cross-origin %s=%s accepted: %d", origin.key, origin.value, w.Code)
				}
			}
			for _, unknownLength := range []bool{false, true} {
				r := httptest.NewRequest("POST", "/webhook", bytes.NewReader(bytes.Repeat([]byte("x"), (64<<10)+1)))
				authorize(r)
				if unknownLength {
					r.ContentLength = -1
					r.TransferEncoding = []string{"chunked"}
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 413 {
					t.Errorf("oversized body (unknown=%t): %d", unknownLength, w.Code)
				}
			}
			r := httptest.NewRequest("POST", "/webhook", nil)
			authorize(r)
			r.Header.Add("Authorization", "Bearer wrong")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Errorf("duplicate credentials accepted: %d", w.Code)
			}
			if s.calls.Load() != 0 {
				t.Errorf("rejected requests triggered %d operations", s.calls.Load())
			}
			r = httptest.NewRequest("POST", "/webhook", strings.NewReader(`{"fixture":true}`))
			authorize(r)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 202 || s.calls.Load() != 1 {
				t.Fatalf("valid webhook: %d calls=%d", w.Code, s.calls.Load())
			}
			r = httptest.NewRequest("GET", "/status", nil)
			authorize(r)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			var status syncer.Status
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Path != s.Status().Path {
				t.Fatal("status failed to preserve JSON data")
			}
			if strings.Contains(w.Body.String(), "<script>") || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
				t.Error("missing safe JSON response headers/escaping")
			}
		})
	}
}

func FuzzSecurityUnauthorizedRequest(f *testing.F) {
	for _, path := range []string{"/webhook", "/status", "/metrics", "/readyz/../webhook", "/%2e%2e/webhook", "//webhook", "/<script>alert(1)</script>"} {
		f.Add(path, "POST", "Bearer wrong")
	}
	f.Fuzz(func(t *testing.T, path, method, auth string) {
		if len(path)+len(method)+len(auth) > 4096 {
			t.Skip()
		}
		r, err := http.NewRequest(method, "http://service.invalid"+path, nil)
		if err != nil || r.URL.Host != "service.invalid" {
			return
		}
		if auth == "Bearer fixture-token" {
			return
		}
		r.Header.Set("Authorization", auth)
		s := &securityService{}
		w := httptest.NewRecorder()
		Handler(config.Config{HTTPToken: "fixture-token"}, s, prometheus.NewRegistry()).ServeHTTP(w, r)
		if s.calls.Load() != 0 {
			t.Fatal("unauthorized request changed state")
		}
		body, _ := io.ReadAll(w.Result().Body)
		if bytes.Contains(body, []byte("fixture-token")) {
			t.Fatal("response disclosed credential")
		}
	})
}
