// Package httpserver exposes an instance-local control and monitoring API.
package httpserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"git-sync/internal/config"
	"git-sync/internal/syncer"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/net/netutil"
)

type Service interface {
	Status() syncer.Status
	Trigger() bool
}

const (
	maxRequestBody = 64 << 10
	maxConnections = 128
	maxRequests    = 16
)

func Handler(cfg config.Config, s Service, gatherer prometheus.Gatherer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			method(w, "GET")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(s.Status()); err != nil {
			return // The response has started; a disconnected peer cannot receive a replacement.
		}
	})
	mux.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			method(w, "POST")
			return
		}
		if !s.Trigger() {
			http.Error(w, "worker stopping", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintln(w, `{"status":"accepted"}`)
	})
	mux.Handle("/metrics", promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{}))
	protected := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed := false
		if cfg.HTTPUsername != "" {
			u, p, ok := r.BasicAuth()
			allowed = ok && equal(u, cfg.HTTPUsername) && equal(p, cfg.HTTPPassword)
			if !allowed {
				w.Header().Set("WWW-Authenticate", `Basic realm="git-sync"`)
			}
		} else if cfg.HTTPToken != "" {
			allowed = equal(r.Header.Get("Authorization"), "Bearer "+cfg.HTTPToken)
		}
		// Multiple credentials have no unambiguous identity across HTTP intermediaries.
		if !allowed || len(r.Header.Values("Authorization")) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if r.ContentLength > maxRequestBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		// Read before triggering any action; Content-Length alone misses chunked bodies.
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "invalid request body", http.StatusBadRequest)
			}
			return
		}
		mux.ServeHTTP(w, r)
	})
	public := http.NewServeMux()
	for _, path := range []string{"/livez", "/readyz"} {
		path := path
		public.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				method(w, "GET")
				return
			}
			if path == "/readyz" && !s.Status().Ready {
				http.Error(w, "data directory is not fully applied", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, "ok")
		})
	}
	public.Handle("/", protected)
	// Browser ambient Basic credentials must not authorize cross-site writes.
	guarded := http.NewCrossOriginProtection().Handler(public)
	inflight := make(chan struct{}, maxRequests)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		select {
		case inflight <- struct{}{}:
			defer func() { <-inflight }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many concurrent requests", http.StatusTooManyRequests)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}
func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func method(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// Serve returns only after the listener has stopped; its caller owns worker cancellation.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	listener = netutil.LimitListener(listener, maxConnections)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			err = errors.Join(err, server.Close())
		}
		serveErr := <-done
		if err != nil {
			return err
		}
		if serveErr != http.ErrServerClosed {
			return serveErr
		}
		return nil
	}
}
