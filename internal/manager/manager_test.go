package manager

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DarkIgnite/keepload/internal/engine"
)

// slowFile serves data slowly enough to pause it halfway.
func slowFile(t *testing.T, data []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(slowWriter{w}, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	return srv
}

type slowWriter struct{ http.ResponseWriter }

func (s slowWriter) Write(p []byte) (int, error) {
	time.Sleep(2 * time.Millisecond)
	return s.ResponseWriter.Write(p)
}

func newManager(t *testing.T, reg string) *Manager {
	t.Helper()
	m, err := New(reg, engine.Config{Connections: 4, MinSplit: 64 << 10, SaveInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func waitStatus(t *testing.T, m *Manager, id, status string) View {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, err := m.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status == status {
			return v
		}
		if v.Status == StatusError {
			t.Fatalf("download failed: %s", v.Error)
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %q, want %q", v.Status, status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// List must keep answering while downloads pause and resume.
func listQuickly(t *testing.T, m *Manager) {
	t.Helper()
	done := make(chan struct{})
	go func() { m.List(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("List is blocked: the manager lock was not released")
	}
}

func TestPauseResumeAndRestart(t *testing.T) {
	data := bytes.Repeat([]byte("keepload"), 1<<19) // 4 MiB
	srv := slowFile(t, data)
	dir := t.TempDir()
	reg := filepath.Join(dir, "downloads.json")
	m := newManager(t, reg)

	v, err := m.Add(context.Background(), engine.Request{URL: srv.URL + "/f.bin", Output: dir + string(filepath.Separator)}, 4)
	if err != nil {
		t.Fatal(err)
	}
	for {
		if v, _ = m.Get(v.ID); v.Downloaded > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := m.Pause(v.ID); err != nil {
		t.Fatal(err)
	}
	listQuickly(t, m)
	waitStatus(t, m, v.ID, StatusPaused)

	if err := m.Start(v.ID); err != nil {
		t.Fatal(err)
	}
	listQuickly(t, m)
	m.PauseAll()
	listQuickly(t, m)
	waitStatus(t, m, v.ID, StatusPaused)

	// Running when the app closes: continues by itself on the next start.
	m.ResumeAll()
	waitStatus(t, m, v.ID, StatusDownloading)
	m.Shutdown()
	m2 := newManager(t, reg)
	defer m2.Shutdown()
	got := waitStatus(t, m2, v.ID, StatusDone)
	b, err := os.ReadFile(got.Path)
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("finished file wrong: %v", err)
	}
	if running, _ := m2.Activity(); running != 0 {
		t.Errorf("Activity reports %d running after finish", running)
	}
}

func TestPausedStaysPausedAfterRestart(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 4<<20)
	srv := slowFile(t, data)
	dir := t.TempDir()
	reg := filepath.Join(dir, "downloads.json")
	m := newManager(t, reg)
	v, err := m.Add(context.Background(), engine.Request{URL: srv.URL + "/f.bin", Output: dir + string(filepath.Separator)}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Pause(v.ID); err != nil {
		t.Fatal(err)
	}
	m.Shutdown()
	m2 := newManager(t, reg)
	defer m2.Shutdown()
	time.Sleep(200 * time.Millisecond)
	if got, _ := m2.Get(v.ID); got.Status != StatusPaused {
		t.Fatalf("status after restart = %q, want paused", got.Status)
	}
}
