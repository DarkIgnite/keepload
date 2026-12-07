// Package server serves the web UI and its JSON API on localhost.
package server

import (
	"context"
	"crypto/subtle"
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

	"github.com/DarkIgnite/keepload/internal/curlimport"
	"github.com/DarkIgnite/keepload/internal/engine"
	"github.com/DarkIgnite/keepload/internal/manager"
)

//go:embed web
var webFiles embed.FS

// Server is the UI and API for one Manager.
type Server struct {
	m          *manager.Manager
	defaultDir string
	version    string
	token      string // pairing token for the browser extension; "" disables it
	desktop    Desktop
	pair       pairings
}

// Desktop is the native side of the app, when there is one: its window and
// the file manager.
type Desktop interface {
	Show()                    // bring the Keepload window to the front
	Reveal(path string) error // show a file in the file manager
}

// New returns a server for m. defaultDir is where downloads go unless the
// user picks another folder.
func New(m *manager.Manager, defaultDir, version string) *Server {
	return &Server{m: m, defaultDir: defaultDir, version: version, pair: pairings{reqs: map[string]*pairRequest{}}}
}

// SetDesktop connects the API to the app window.
func (s *Server) SetDesktop(d Desktop) { s.desktop = d }

// SetExtensionToken enables the browser extension: requests that carry this
// token in the X-Keepload-Token header may use the API from the extension's
// own origin.
func (s *Server) SetExtensionToken(tok string) { s.token = tok }

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"app": "keepload", "version": s.version})
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"default_dir": s.defaultDir, "version": s.version, "desktop": s.desktop != nil})
	})
	mux.HandleFunc("POST /api/show", func(w http.ResponseWriter, r *http.Request) {
		if s.desktop == nil {
			writeError(w, http.StatusNotFound, errors.New("no app window"))
			return
		}
		s.desktop.Show()
		reply(w, nil)
	})
	mux.HandleFunc("POST /api/pair", s.pairStart)
	mux.HandleFunc("GET /api/pair", s.pairList)
	mux.HandleFunc("GET /api/pair/{id}", s.pairStatus)
	mux.HandleFunc("POST /api/pair/{id}/approve", s.pairDecide(true))
	mux.HandleFunc("POST /api/pair/{id}/deny", s.pairDecide(false))
	mux.HandleFunc("POST /api/pause-all", func(w http.ResponseWriter, r *http.Request) {
		s.m.PauseAll()
		reply(w, nil)
	})
	mux.HandleFunc("POST /api/resume-all", func(w http.ResponseWriter, r *http.Request) {
		s.m.ResumeAll()
		reply(w, nil)
	})
	mux.HandleFunc("POST /api/downloads/{id}/reveal", func(w http.ResponseWriter, r *http.Request) {
		if s.desktop == nil {
			writeError(w, http.StatusNotFound, errors.New("no app window"))
			return
		}
		v, err := s.m.Get(r.PathValue("id"))
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		path := v.Path
		if !v.Done {
			path += engine.PartSuffix
		}
		reply(w, s.desktop.Reveal(path))
	})
	mux.HandleFunc("GET /api/extension/token", s.extensionToken)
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
	return s.guard(mux)
}

type addRequest struct {
	Input string `json:"input"` // a link or a "Copy as cURL" command
	// URL and Headers are the alternative to Input that the browser
	// extension uses: the link plus the cookies, Referer and User-Agent the
	// browser would have sent.
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	Dir         string            `json:"dir"`
	Connections int               `json:"connections"`
	SHA256      string            `json:"sha256"`
}

func (s *Server) add(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if !readJSON(w, r, &req) {
		return
	}
	src, err := req.source()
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

// source returns the link and headers of an add request.
func (req *addRequest) source() (*curlimport.Request, error) {
	if strings.TrimSpace(req.URL) == "" {
		return curlimport.Parse(req.Input)
	}
	u := strings.TrimSpace(req.URL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, errors.New("only http and https links are supported")
	}
	h := http.Header{}
	for k, v := range req.Headers {
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k+v, "\r\n") {
			return nil, errors.New("invalid header")
		}
		h.Set(k, v)
	}
	return &curlimport.Request{URL: u, Header: h}, nil
}

// extensionToken shows the pairing token to the UI's own page, so the user
// can copy it into the extension. Other sites cannot read it: browsers block
// cross-origin reads of this response, and the checks below refuse requests
// that say they come from somewhere else (including extensions).
func (s *Server) extensionToken(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Header.Get(TokenHeader) != "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"enabled": s.token != "", "token": s.token})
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

// guard only lets the UI's own page and the paired browser extension use the
// API. The server listens on localhost, but any web page the user opens could
// still send requests to it; checking Host stops DNS rebinding and checking
// Origin stops other sites from starting downloads.
//
// The extension's requests come from chrome-extension://<id>, so it proves
// itself with the pairing token instead. A web page cannot learn the token,
// and a wrong token is refused outright rather than falling back to the
// Origin checks.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" && host != "[::1]" && host != "::1" {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if tok := r.Header.Get(TokenHeader); tok != "" {
			if s.token == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
				http.Error(w, "wrong pairing token", http.StatusForbidden)
				return
			}
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && !isExtensionOrigin(origin) && origin != "http://"+r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin := r.Header.Get("Origin")
			// An extension may ask to pair; the user then has to allow it.
			pairing := r.Method == http.MethodPost && r.URL.Path == "/api/pair" && isExtensionOrigin(origin)
			if origin != "" && origin != "http://"+r.Host && !pairing {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" && !pairing {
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

func isExtensionOrigin(origin string) bool {
	for _, p := range []string{"chrome-extension://", "moz-extension://", "extension://"} {
		if strings.HasPrefix(origin, p) {
			return true
		}
	}
	return false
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
