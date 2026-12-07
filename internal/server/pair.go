package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// One-click pairing for the browser extension. The extension asks to pair,
// Keepload shows the request in its window, and the user allows or denies
// it. Only then does the extension receive the token. Web pages cannot ask:
// a request must come from an extension origin, which browsers do not let
// pages fake.

const (
	pairTTL        = 3 * time.Minute
	maxPendingPair = 3
)

type pairRequest struct {
	ID      string    `json:"id"`
	Origin  string    `json:"origin"`
	Browser string    `json:"browser"`
	Created time.Time `json:"created"`
	status  string    // "pending", "approved", "denied"
}

type pairings struct {
	mu   sync.Mutex
	reqs map[string]*pairRequest
}

func (p *pairings) pruneLocked() {
	for id, r := range p.reqs {
		if time.Since(r.Created) > pairTTL {
			delete(p.reqs, id)
		}
	}
}

// pairStart handles POST /api/pair from an extension.
func (s *Server) pairStart(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if !isExtensionOrigin(origin) {
		writeError(w, http.StatusForbidden, errors.New("only the browser extension can ask to pair"))
		return
	}
	if s.token == "" {
		writeError(w, http.StatusServiceUnavailable, errors.New("pairing is unavailable"))
		return
	}
	var body struct {
		Browser string `json:"browser"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	browser := strings.TrimSpace(body.Browser)
	if len(browser) > 40 {
		browser = browser[:40]
	}
	if browser == "" {
		browser = "A browser"
	}

	s.pair.mu.Lock()
	s.pair.pruneLocked()
	pending := 0
	for _, pr := range s.pair.reqs {
		if pr.status == "pending" {
			pending++
		}
	}
	if pending >= maxPendingPair {
		s.pair.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, errors.New("too many pairing requests; answer the ones in the Keepload window first"))
		return
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	pr := &pairRequest{ID: hex.EncodeToString(b), Origin: origin, Browser: browser, Created: time.Now(), status: "pending"}
	s.pair.reqs[pr.ID] = pr
	s.pair.mu.Unlock()

	if s.desktop != nil {
		s.desktop.Show()
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": pr.ID})
}

// pairStatus handles GET /api/pair/{id}: the extension polls it until the
// user answers. The token is handed out once.
func (s *Server) pairStatus(w http.ResponseWriter, r *http.Request) {
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	s.pair.pruneLocked()
	pr, ok := s.pair.reqs[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("this pairing request expired; try again"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch pr.status {
	case "approved":
		delete(s.pair.reqs, pr.ID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "approved", "token": s.token})
	case "denied":
		delete(s.pair.reqs, pr.ID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "denied"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
	}
}

// pairList handles GET /api/pair for Keepload's own page.
func (s *Server) pairList(w http.ResponseWriter, r *http.Request) {
	if !fromOwnPage(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	s.pair.mu.Lock()
	defer s.pair.mu.Unlock()
	s.pair.pruneLocked()
	list := []*pairRequest{}
	for _, pr := range s.pair.reqs {
		if pr.status == "pending" {
			list = append(list, pr)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	writeJSON(w, http.StatusOK, list)
}

// pairDecide handles POST /api/pair/{id}/approve and /deny. Only Keepload's
// own page may answer: never an extension, paired or not.
func (s *Server) pairDecide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fromOwnPage(r) || r.Header.Get("Origin") != "http://"+r.Host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		s.pair.mu.Lock()
		defer s.pair.mu.Unlock()
		pr, ok := s.pair.reqs[r.PathValue("id")]
		if !ok || pr.status != "pending" {
			writeError(w, http.StatusNotFound, errors.New("this pairing request expired"))
			return
		}
		if approve {
			pr.status = "approved"
		} else {
			pr.status = "denied"
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// fromOwnPage reports whether a request plausibly comes from Keepload's own
// page and not from an extension (with or without the token).
func fromOwnPage(r *http.Request) bool {
	if r.Header.Get(TokenHeader) != "" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	return true
}
