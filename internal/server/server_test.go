package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ryanfadhila/lanjut/internal/engine"
	"github.com/ryanfadhila/lanjut/internal/manager"
)

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := manager.New(filepath.Join(dir, "reg.json"), engine.Config{Connections: 4, MinSplit: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Shutdown)
	srv := httptest.NewServer(New(m, dir, "test").Handler())
	t.Cleanup(srv.Close)
	return srv, dir
}

func TestAddAndFinish(t *testing.T) {
	data := bytes.Repeat([]byte("lanjut!"), 300_000)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer files.Close()
	srv, dir := newTestServer(t)

	body, _ := json.Marshal(addRequest{Input: "curl '" + files.URL + "/data.bin' -H 'cookie: a=1'", Dir: dir})
	resp, err := http.Post(srv.URL+"/api/downloads", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("add: %s", resp.Status)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(srv.URL + "/api/downloads")
		if err != nil {
			t.Fatal(err)
		}
		var list []manager.View
		_ = json.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if len(list) == 1 && list[0].Status == manager.StatusDone {
			break
		}
		if len(list) == 1 && list[0].Status == manager.StatusError {
			t.Fatal(list[0].Error)
		}
		if time.Now().After(deadline) {
			t.Fatalf("not done: %+v", list)
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, err := os.ReadFile(filepath.Join(dir, "data.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("downloaded file wrong: %v", err)
	}
}

func TestGuard(t *testing.T) {
	srv, _ := newTestServer(t)
	post := func(mod func(*http.Request)) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/downloads", strings.NewReader(`{"input":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		mod(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post(func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); c != http.StatusForbidden {
		t.Errorf("foreign Origin: %d, want 403", c)
	}
	if c := post(func(r *http.Request) { r.Host = "evil.example:7878" }); c != http.StatusForbidden {
		t.Errorf("foreign Host: %d, want 403", c)
	}
	if c := post(func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }); c != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain body: %d, want 415", c)
	}
	if c := post(func(r *http.Request) { r.Header.Set("Origin", srv.URL) }); c == http.StatusForbidden {
		t.Errorf("own Origin was refused")
	}
}
