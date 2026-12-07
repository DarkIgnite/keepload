// Package server serves the web UI and its JSON API on localhost.
package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ryanfadhila/lanjut/internal/curlimport"
	"github.com/ryanfadhila/lanjut/internal/engine"
	"github.com/ryanfadhila/lanjut/internal/manager"
)

//go:embed web
var webFiles embed.FS

// Server is the UI and API for one Manager.
type Server struct {
	m          *manager.Manager
	defaultDir string
	version    string
}

// New returns a server for m. defaultDir is where downloads go unless the
// user picks another folder.
func New(m *manager.Manager, defaultDir, version string) *Server {
	return &Server{m: m, defaultDir: defaultDir, version: version}
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"app": "lanjut", "version": s.version})
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"default_dir": s.defaultDir, "version": s.version})
	})
	mux.HandleFunc("GET /api/downloads", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.m.List())
	})
	mux.HandleFunc("POST /api/downloads", s.add)
	mux.HandleFunc("POST /api/downloads/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		reply(w, s.m.Pause(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/downloads/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		reply(w, s.m.Start(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/downloads/{id}/link", s.setLink)
	mux.HandleFunc("DELETE /api/downloads/{id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, s.m.Remove(r.PathValue("id"), r.URL.Query().Get("files") == "1"))
	})
	return guard(mux)
}

type addRequest struct {
	Input       string `json:"input"` // a link or a "Copy as cURL" command
	Dir         string `json:"dir"`
	Connections int    `json:"connections"`
	SHA256      string `json:"sha256"`
}

func (s *Server) add(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if !readJSON(w, r, &req) {
		return
	}
	src, err := curlimport.Parse(req.Input)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	dir := strings.TrimSpace(req.Dir)
	if dir == "" {
		dir = s.defaultDir
	}
	if !filepath.IsAbs(dir) {
		writeError(w, http.StatusBadRequest, errors.New("the folder must be a full path, like C:\\Downloads"))
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	v, err := s.m.Add(ctx, engine.Request{
		URL: src.URL, Header: src.Header, Output: dir + string(filepath.Separator), SHA256: strings.TrimSpace(req.SHA256),
	}, req.Connections)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) setLink(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if !readJSON(w, r, &req) {
		return
	}
	src, err := curlimport.Parse(req.Input)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	var h http.Header
	if len(src.Header) > 0 {
		h = src.Header
	}
	reply(w, s.m.SetLink(ctx, r.PathValue("id"), src.URL, h))
}

// guard only lets the UI's own page use the API. The server listens on
// localhost, but any web page the user opens could still send requests to
// it; checking Host stops DNS rebinding and checking Origin stops other
// sites from starting downloads.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" && host != "[::1]" && host != "::1" {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'")
		next.ServeHTTP(w, r)
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("expected JSON"))
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, err error) {
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}
