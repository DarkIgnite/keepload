package engine

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer serves one file and can misbehave like a bad network.
type fakeServer struct {
	mu       sync.Mutex
	data     []byte
	etag     string
	noRange  bool          // answer 200 with the whole file, ignore Range
	noLength bool          // with noRange: chunked, no Content-Length
	flaky    bool          // cut each response after a random number of bytes
	stall    bool          // stop sending (but keep the connection) instead of cutting
	throttle time.Duration // pause after every write
	status   int           // answer this status to everything

	served atomic.Int64 // body bytes sent
}

func newFakeServer(t *testing.T, size int) (*fakeServer, *httptest.Server) {
	t.Helper()
	fs := &fakeServer{}
	fs.setData(randomBytes(t, size))
	srv := httptest.NewServer(fs)
	t.Cleanup(srv.Close)
	return fs, srv
}

func (fs *fakeServer) setData(b []byte) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.data = b
	sum := sha256.Sum256(b)
	fs.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
}

func (fs *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fs.mu.Lock()
	data, etag, status := fs.data, fs.etag, fs.status
	noRange, noLength, flaky, stall, throttle := fs.noRange, fs.noLength, fs.flaky, fs.stall, fs.throttle
	fs.mu.Unlock()

	if status != 0 {
		w.WriteHeader(status)
		return
	}
	bw := &badWriter{ResponseWriter: w, fs: fs, ctx: r.Context(), throttle: throttle, budget: -1, stall: stall}
	if flaky || stall {
		bw.budget = int64(64<<10 + rand.IntN(1<<20))
	}
	if noRange {
		if !noLength {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		w.WriteHeader(http.StatusOK)
		for off := 0; off < len(data); off += 32 << 10 {
			bw.Write(data[off:min(off+32<<10, len(data))])
			if noLength {
				w.(http.Flusher).Flush()
			}
		}
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Disposition", `attachment; filename="backup.tar"`)
	http.ServeContent(bw, r, "", time.Time{}, bytes.NewReader(data))
}

type badWriter struct {
	http.ResponseWriter
	fs       *fakeServer
	ctx      context.Context
	throttle time.Duration
	budget   int64
	stall    bool
}

func (w *badWriter) Write(p []byte) (int, error) {
	if w.budget >= 0 && int64(len(p)) > w.budget {
		if w.stall {
			w.ResponseWriter.(http.Flusher).Flush()
			<-w.ctx.Done() // keep the connection open, send nothing
		}
		panic(http.ErrAbortHandler) // drop the connection
	}
	if w.budget >= 0 {
		w.budget -= int64(len(p))
	}
	if w.throttle > 0 {
		time.Sleep(w.throttle)
	}
	n, err := w.ResponseWriter.Write(p)
	w.fs.served.Add(int64(n))
	return n, err
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := crand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func testConfig() Config {
	return Config{
		Connections:  4,
		MinSplit:     128 << 10,
		IdleTimeout:  300 * time.Millisecond,
		SaveInterval: 50 * time.Millisecond,
		BackoffMax:   20 * time.Millisecond,
	}
}

func run(t *testing.T, d *Download) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := d.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func checkFile(t *testing.T, d *Download, want []byte) {
	t.Helper()
	got, err := os.ReadFile(d.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("file content differs: got %d bytes, want %d", len(got), len(want))
	}
	for _, leftover := range []string{d.Path() + PartSuffix, d.Path() + StateSuffix} {
		if exists(leftover) {
			t.Errorf("%s was left behind", filepath.Base(leftover))
		}
	}
	if p := d.Progress(); !p.Done || p.Downloaded != int64(len(want)) {
		t.Errorf("progress after finish = done %v, %d bytes", p.Done, p.Downloaded)
	}
}

func TestDownload(t *testing.T) {
	fs, srv := newFakeServer(t, 5<<20+123)
	dir := t.TempDir()
	d, err := Open(context.Background(), Request{URL: srv.URL + "/x", Output: dir}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(d.Path()) != "backup.tar" {
		t.Errorf("name = %q, want backup.tar from Content-Disposition", filepath.Base(d.Path()))
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestFlakyConnections(t *testing.T) {
	fs, srv := newFakeServer(t, 8<<20)
	fs.flaky = true
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	checkFile(t, d, fs.data)
	if d.Progress().Retries == 0 {
		t.Error("expected retries with a flaky server")
	}
}

func TestStalledConnections(t *testing.T) {
	fs, srv := newFakeServer(t, 3<<20)
	fs.stall = true
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

// The network is completely down for a while, then comes back.
func TestNetworkOutage(t *testing.T) {
	fs, srv := newFakeServer(t, 4<<20)
	fs.throttle = time.Millisecond
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		waitFor(t, func() bool { return d.Progress().Downloaded > 1<<20 })
		fs.mu.Lock()
		fs.status = http.StatusBadGateway
		fs.mu.Unlock()
		srv.CloseClientConnections()
		time.Sleep(300 * time.Millisecond)
		fs.mu.Lock()
		fs.status = 0
		fs.mu.Unlock()
	}()
	run(t, d)
	checkFile(t, d, fs.data)
}

func waitFor(t *testing.T, cond func() bool) {
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Error("timed out waiting")
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// partial downloads a third of the file, then stops like a closed app.
func partial(t *testing.T, fs *fakeServer, d *Download) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		waitFor(t, func() bool { return d.Progress().Downloaded > int64(len(fs.data))/3 })
		cancel()
	}()
	if err := d.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after cancel = %v, want context.Canceled", err)
	}
	if !exists(d.StatePath()) {
		t.Fatal("no state file after pause")
	}
}

func TestResumeAfterRestart(t *testing.T) {
	fs, srv := newFakeServer(t, 6<<20)
	fs.throttle = time.Millisecond
	dir := t.TempDir()
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: dir}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	partial(t, fs, d)
	have := d.Progress().Downloaded

	// A new process: open the same request again.
	fs.served.Store(0)
	fs.throttle = 0
	// No range splitting this time: a split connection wastes what was in
	// flight, which would blur the byte count below.
	cfg := testConfig()
	cfg.MinSplit = 1 << 30
	d2, err := Open(context.Background(), Request{URL: srv.URL, Output: dir}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Path() != d.Path() {
		t.Fatalf("reopened at %s, want %s", d2.Path(), d.Path())
	}
	if got := d2.Progress().Downloaded; got != have {
		t.Fatalf("reopened with %d bytes done, want %d", got, have)
	}
	run(t, d2)
	checkFile(t, d2, fs.data)
	// Only the missing bytes (and one byte per probe) may be sent again.
	if sent := fs.served.Load(); sent > int64(len(fs.data))-have+16 {
		t.Errorf("server sent %d bytes on resume, expected about %d", sent, int64(len(fs.data))-have)
	}
}

func TestLoadFromStateFile(t *testing.T) {
	fs, srv := newFakeServer(t, 4<<20)
	fs.throttle = time.Millisecond
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	partial(t, fs, d)
	d2, err := Load(d.StatePath(), testConfig())
	if err != nil {
		t.Fatal(err)
	}
	run(t, d2)
	checkFile(t, d2, fs.data)
}

func TestRemoteChangedIsRefused(t *testing.T) {
	fs, srv := newFakeServer(t, 4<<20)
	fs.throttle = time.Millisecond
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	partial(t, fs, d)
	fs.setData(randomBytes(t, 4<<20)) // same size, new content: caught by ETag
	if err := d.Run(context.Background()); !errors.Is(err, ErrRemoteChanged) {
		t.Fatalf("Run = %v, want ErrRemoteChanged", err)
	}
	fs.setData(randomBytes(t, 5<<20))
	if err := d.Run(context.Background()); !errors.Is(err, ErrRemoteChanged) {
		t.Fatalf("Run = %v, want ErrRemoteChanged", err)
	}
}

func TestExpiredLinkThenRefresh(t *testing.T) {
	fs, srv := newFakeServer(t, 4<<20)
	fs.throttle = time.Millisecond
	d, err := Open(context.Background(), Request{URL: srv.URL + "/old", Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		waitFor(t, func() bool { return d.Progress().Downloaded > 1<<20 })
		fs.mu.Lock()
		fs.status = http.StatusForbidden // the signed link expired
		fs.mu.Unlock()
		srv.CloseClientConnections()
	}()
	err = d.Run(context.Background())
	var he *HTTPError
	if !errors.As(err, &he) || he.Code != http.StatusForbidden {
		t.Fatalf("Run = %v, want a 403 HTTPError", err)
	}
	if d.Progress().LastError == "" {
		t.Error("the error should be shown in the progress")
	}

	fs.mu.Lock()
	fs.status = 0
	fs.throttle = 0
	fs.mu.Unlock()
	if err := d.SetSource(context.Background(), srv.URL+"/new", nil); err != nil {
		t.Fatal(err)
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestNoRangeSupport(t *testing.T) {
	fs, srv := newFakeServer(t, 2<<20)
	fs.noRange = true
	d, err := Open(context.Background(), Request{URL: srv.URL + "/file.iso", Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if d.Progress().Resumable {
		t.Error("server without Range reported as resumable")
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestUnknownSize(t *testing.T) {
	fs, srv := newFakeServer(t, 1<<20+7)
	fs.noRange, fs.noLength = true, true
	d, err := Open(context.Background(), Request{URL: srv.URL + "/stream.bin", Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if d.Progress().Size != -1 {
		t.Errorf("size = %d, want -1 (unknown)", d.Progress().Size)
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestEmptyFile(t *testing.T) {
	fs, srv := newFakeServer(t, 0)
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestChecksum(t *testing.T) {
	fs, srv := newFakeServer(t, 1<<20)
	sum := sha256.Sum256(fs.data)
	good := hex.EncodeToString(sum[:])

	d, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir(), SHA256: good}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	run(t, d)
	checkFile(t, d, fs.data)

	bad := hex.EncodeToString(make([]byte, 32))
	d, err = Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir(), SHA256: bad}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Run(context.Background()); !errors.Is(err, ErrChecksum) {
		t.Fatalf("Run = %v, want ErrChecksum", err)
	}
}

func TestDoesNotOverwrite(t *testing.T) {
	fs, srv := newFakeServer(t, 100<<10)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backup.tar"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := Open(context.Background(), Request{URL: srv.URL, Output: dir}, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(d.Path()) != "backup (2).tar" {
		t.Errorf("name = %q, want backup (2).tar", filepath.Base(d.Path()))
	}
	run(t, d)
	checkFile(t, d, fs.data)
}

func TestHTTPErrorOnOpen(t *testing.T) {
	fs, srv := newFakeServer(t, 10)
	fs.status = http.StatusNotFound
	_, err := Open(context.Background(), Request{URL: srv.URL, Output: t.TempDir()}, testConfig())
	var he *HTTPError
	if !errors.As(err, &he) || he.Code != 404 {
		t.Fatalf("Open = %v, want 404", err)
	}
}

func TestParseContentRange(t *testing.T) {
	for _, c := range []struct {
		in                string
		start, end, total int64
		ok                bool
	}{
		{"bytes 0-0/1234", 0, 0, 1234, true},
		{"bytes 100-199/*", 100, 199, -1, true},
		{"bytes */0", -1, -1, 0, true},
		{"items 0-1/2", 0, 0, 0, false},
		{"bytes 5-1/10", 0, 0, 0, false},
		{"garbage", 0, 0, 0, false},
	} {
		s, e, tot, ok := parseContentRange(c.in)
		if ok != c.ok || (ok && (s != c.start || e != c.end || tot != c.total)) {
			t.Errorf("parseContentRange(%q) = %d %d %d %v", c.in, s, e, tot, ok)
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"backup.tar.gz":       "backup.tar.gz",
		"../../etc/passwd":    "passwd",
		`C:\Windows\evil.exe`: "evil.exe",
		"a:b*c?.txt":          "a_b_c_.txt",
		"CON.txt":             "_CON.txt",
		"  . ":                "",
	} {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
