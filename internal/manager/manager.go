// Package manager keeps the list of downloads for the web UI, runs them,
// and remembers them across restarts.
package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/DarkIgnite/keepload/internal/engine"
)

// Status of a download in the list.
const (
	StatusDownloading = "downloading"
	StatusPaused      = "paused"
	StatusDone        = "done"
	StatusError       = "error"
)

// entry is what the registry file keeps about each download.
type entry struct {
	ID          string    `json:"id"`
	Path        string    `json:"path"`
	Status      string    `json:"status"`
	Error       string    `json:"error,omitempty"`
	WantsRun    bool      `json:"wants_run"` // running when the app closed: continue on start
	Connections int       `json:"connections"`
	Size        int64     `json:"size"`
	URL         string    `json:"url"`
	Added       time.Time `json:"added"`
	Finished    time.Time `json:"finished,omitzero"`
}

type item struct {
	entry
	d       *engine.Download // nil when done or its state file is gone
	cancel  context.CancelFunc
	runDone chan struct{}
}

// View is one row of the download list.
type View struct {
	ID       string    `json:"id"`
	Status   string    `json:"status"`
	Error    string    `json:"error,omitempty"`
	Added    time.Time `json:"added"`
	Finished time.Time `json:"finished,omitzero"`
	ETA      float64   `json:"eta"` // seconds, 0 when unknown
	engine.Progress
}

// Manager runs downloads and persists the list.
type Manager struct {
	mu       sync.Mutex
	items    map[string]*item
	registry string
	cfg      engine.Config
}

// New loads the list saved at registry and continues the downloads that
// were running when the app last closed.
func New(registry string, cfg engine.Config) (*Manager, error) {
	m := &Manager{items: map[string]*item{}, registry: registry, cfg: cfg}
	data, err := os.ReadFile(registry)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var entries []entry
	if len(data) > 0 {
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, fmt.Errorf("reading %s: %w", registry, err)
		}
	}
	for _, e := range entries {
		it := &item{entry: e}
		if e.Status != StatusDone {
			d, err := engine.Load(e.Path+engine.StateSuffix, m.config(e.Connections))
			if err != nil {
				it.Status, it.Error, it.WantsRun = StatusError, "progress file is missing or unreadable: "+err.Error(), false
			} else {
				it.d = d
				if it.Status == StatusDownloading {
					it.Status = StatusPaused
				}
			}
		}
		m.items[it.ID] = it
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.WantsRun && it.d != nil {
			m.startLocked(it)
		}
	}
	return m, nil
}

func (m *Manager) config(conns int) engine.Config {
	c := m.cfg
	if conns > 0 {
		c.Connections = conns
	}
	return c
}

// Add opens a download and starts it. If the same file is already in the
// list, that download is continued instead.
func (m *Manager) Add(ctx context.Context, req engine.Request, conns int) (View, error) {
	d, err := engine.Open(ctx, req, m.config(conns))
	if err != nil {
		return View{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.Path == d.Path() && it.Status != StatusDone {
			if it.d != nil && it.d.Running() {
				return m.viewLocked(it), nil
			}
			it.d, it.URL, it.Error = d, req.URL, ""
			m.startLocked(it)
			return m.viewLocked(it), nil
		}
	}
	p := d.Progress()
	it := &item{
		entry: entry{
			ID: newID(), Path: d.Path(), Connections: conns, Size: p.Size,
			URL: req.URL, Added: time.Now().UTC(),
		},
		d: d,
	}
	m.items[it.ID] = it
	m.startLocked(it)
	return m.viewLocked(it), nil
}

// Start continues a paused or failed download.
func (m *Manager) Start(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, err := m.getLocked(id)
	if err != nil {
		return err
	}
	if it.d == nil {
		return errors.New("this download cannot be continued")
	}
	if it.cancel != nil {
		return nil // already running
	}
	m.startLocked(it)
	return nil
}

func (m *Manager) startLocked(it *item) {
	ctx, cancel := context.WithCancel(context.Background())
	it.cancel, it.runDone = cancel, make(chan struct{})
	it.Status, it.Error, it.WantsRun = StatusDownloading, "", true
	d, done := it.d, it.runDone
	m.persistLocked()
	go func() {
		err := d.Run(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		it.cancel = nil
		close(done)
		switch {
		case err == nil:
			p := d.Progress()
			it.Status, it.Path, it.Size, it.Finished = StatusDone, p.Path, p.Size, time.Now().UTC()
			it.WantsRun = false
		case errors.Is(err, context.Canceled):
			it.Status = StatusPaused
		default:
			it.Status, it.Error, it.WantsRun = StatusError, err.Error(), false
		}
		m.persistLocked()
	}()
}

// Get returns one download.
func (m *Manager) Get(id string) (View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, err := m.getLocked(id)
	if err != nil {
		return View{}, err
	}
	return m.viewLocked(it), nil
}

// PauseAll pauses every running download.
func (m *Manager) PauseAll() {
	m.mu.Lock()
	running := []*item{}
	for _, it := range m.items {
		if it.cancel != nil {
			it.WantsRun = false
			running = append(running, it)
		}
	}
	for _, it := range running {
		m.stopLocked(it)
	}
	m.persistLocked()
	m.mu.Unlock()
}

// ResumeAll starts every paused download. Failed ones are left alone, since
// most need a new link.
func (m *Manager) ResumeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.d != nil && it.cancel == nil && it.Status == StatusPaused {
			m.startLocked(it)
		}
	}
}

// Activity reports how many downloads are running and their total speed.
func (m *Manager) Activity() (running int, speed float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.cancel != nil && it.d != nil {
			running++
			speed += it.d.Progress().Speed
		}
	}
	return running, speed
}

// Pause stops a download; its progress is kept.
func (m *Manager) Pause(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, err := m.getLocked(id)
	if err != nil {
		return err
	}
	it.WantsRun = false
	m.stopLocked(it)
	m.persistLocked()
	return nil
}

// stopLocked cancels a running download and waits for it to save. It
// releases m.mu while waiting.
func (m *Manager) stopLocked(it *item) {
	cancel, done := it.cancel, it.runDone
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	m.mu.Lock()
}

// SetLink points a stopped download at a new link for the same file.
func (m *Manager) SetLink(ctx context.Context, id, rawURL string, h http.Header) error {
	m.mu.Lock()
	it, err := m.getLocked(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if it.d == nil {
		m.mu.Unlock()
		return errors.New("this download cannot be continued")
	}
	wasRunning := it.cancel != nil
	m.stopLocked(it)
	d := it.d
	m.mu.Unlock()

	if err := d.SetSource(ctx, rawURL, h); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it.URL, it.Error = rawURL, ""
	if it.Status == StatusError || wasRunning {
		m.startLocked(it)
	} else {
		m.persistLocked()
	}
	return nil
}

// Remove takes a download off the list. With deleteFiles, the partial
// file and its progress are deleted too (a finished file is never deleted).
func (m *Manager) Remove(id string, deleteFiles bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, err := m.getLocked(id)
	if err != nil {
		return err
	}
	m.stopLocked(it)
	if deleteFiles && it.Status != StatusDone {
		_ = os.Remove(it.Path + engine.PartSuffix)
		_ = os.Remove(it.Path + engine.StateSuffix)
	}
	delete(m.items, id)
	m.persistLocked()
	return nil
}

// List returns all downloads, newest first.
func (m *Manager) List() []View {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]View, 0, len(m.items))
	for _, it := range m.items {
		out = append(out, m.viewLocked(it))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.After(out[j].Added) })
	return out
}

func (m *Manager) viewLocked(it *item) View {
	v := View{ID: it.ID, Status: it.Status, Error: it.Error, Added: it.Added, Finished: it.Finished}
	if it.d != nil {
		v.Progress = it.d.Progress()
	} else {
		v.Progress = engine.Progress{
			Path: it.Path, Name: filepath.Base(it.Path), URL: it.URL,
			Size: it.Size, Downloaded: max(it.Size, 0), Done: it.Status == StatusDone,
		}
	}
	if v.Status == StatusDone {
		v.Done, v.Speed, v.LastError = true, 0, ""
	}
	if v.Speed > 0 && v.Size > 0 {
		v.ETA = float64(v.Size-v.Downloaded) / v.Speed
	}
	return v
}

func (m *Manager) getLocked(id string) (*item, error) {
	it, ok := m.items[id]
	if !ok {
		return nil, fmt.Errorf("no download with id %q", id)
	}
	return it, nil
}

// Shutdown stops every download, saving progress. Downloads that were
// running continue the next time the manager starts.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	running := make([]*item, 0, len(m.items))
	for _, it := range m.items {
		if it.cancel != nil {
			running = append(running, it)
		}
	}
	// WantsRun stays set, so these continue on the next start.
	for _, it := range running {
		m.stopLocked(it)
	}
	m.persistLocked()
}

func (m *Manager) persistLocked() {
	entries := make([]entry, 0, len(m.items))
	for _, it := range m.items {
		e := it.entry
		if it.d != nil && e.Status != StatusDone {
			e.Path = it.d.Path()
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Added.Before(entries[j].Added) })
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(m.registry), 0o755); err != nil {
		return
	}
	tmp := m.registry + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, m.registry)
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
