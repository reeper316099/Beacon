// Package api is the local control API: 127.0.0.1, an ephemeral port and a per-launch bearer token.
// It is used by the CLI and the end-to-end tests; it is not the search hot path.
package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type Handlers struct {
	Toggle func()
	Show   func()
	Hide   func()
	Status func() any
	Query  func(text string) []any
	Run    func(script string, args []string) any
	Reload func()
	// E2E runs JavaScript in a window: launcher, settings or onboarding (end-to-end tests only; nil =
	// the route doesn't exist).
	E2E func(window, js string) (any, error)
}

// Info is what runtime/api.json holds.
type Info struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

type Server struct {
	srv  *http.Server
	Info Info
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// Start listens on 127.0.0.1 and writes runtime/api.json (mode 0600) under dataDir.
func Start(dataDir string, h Handlers) (*Server, error) {
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tok)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	host := "127.0.0.1:" + strconv.Itoa(port)
	expected := []byte("Bearer " + token)
	ok := func(w http.ResponseWriter) { writeJSON(w, 200, map[string]bool{"ok": true}) }

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/toggle", func(w http.ResponseWriter, _ *http.Request) { h.Toggle(); ok(w) })
	mux.HandleFunc("POST /v1/show", func(w http.ResponseWriter, _ *http.Request) { h.Show(); ok(w) })
	mux.HandleFunc("POST /v1/hide", func(w http.ResponseWriter, _ *http.Request) { h.Hide(); ok(w) })
	mux.HandleFunc("POST /v1/reload", func(w http.ResponseWriter, _ *http.Request) { h.Reload(); ok(w) })
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, h.Status()) })
	mux.HandleFunc("POST /v1/query", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Text *string `json:"text"`
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Text == nil || len([]rune(*b.Text)) > 500 {
			writeJSON(w, 400, map[string]string{"error": "text required"})
			return
		}
		items := h.Query(*b.Text)
		if items == nil {
			items = []any{}
		}
		writeJSON(w, 200, map[string]any{"items": items})
	})
	mux.HandleFunc("POST /v1/run", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Script any   `json:"script"`
			Args   []any `json:"args"`
		}
		err := json.NewDecoder(r.Body).Decode(&b)
		script, isStr := b.Script.(string)
		var args []string
		bad := err != nil || !isStr || script == "" || len(b.Args) > 50
		for _, a := range b.Args {
			s, ok := a.(string)
			if !ok || len([]rune(s)) > 4000 {
				bad = true
				break
			}
			args = append(args, s)
		}
		if bad {
			writeJSON(w, 400, map[string]string{"error": "script and string args required"})
			return
		}
		if args == nil {
			args = []string{}
		}
		writeJSON(w, 200, h.Run(script, args))
	})

	if h.E2E != nil {
		mux.HandleFunc("POST /v1/e2e/eval", func(w http.ResponseWriter, r *http.Request) {
			var b struct {
				JS     string `json:"js"`
				Window string `json:"window"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&b) != nil || b.JS == "" {
				writeJSON(w, 400, map[string]string{"error": "js required"})
				return
			}
			if b.Window == "" {
				b.Window = "launcher"
			}
			v, err := h.E2E(b.Window, b.JS)
			if err != nil {
				writeJSON(w, 200, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"value": v})
		})
	}

	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Block browsers (CSRF / DNS rebinding): no Origin, and Host must be our loopback address.
		if r.Header.Get("Origin") != "" || r.Host != host {
			writeJSON(w, 403, map[string]string{"error": "forbidden"})
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
			writeJSON(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		if r.URL.Path != "/v1/e2e/eval" {
			r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
		}
		mux.ServeHTTP(w, r)
		io.Copy(io.Discard, r.Body)
	})
	s := &Server{srv: &http.Server{Handler: guard, ReadHeaderTimeout: 5 * time.Second}, Info: Info{Port: port, Token: token, PID: os.Getpid()}}
	go s.srv.Serve(ln)

	dir := filepath.Join(dataDir, "runtime")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.srv.Close()
		return nil, err
	}
	b, _ := json.Marshal(s.Info)
	file := filepath.Join(dir, "api.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		s.srv.Close()
		return nil, err
	}
	_ = os.Chmod(file, 0o600)
	return s, nil
}

func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}
