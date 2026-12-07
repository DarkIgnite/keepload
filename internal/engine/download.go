// Package engine downloads one file over HTTP with several connections and
// keeps enough state on disk to continue after a network drop, a crash or a
// restart.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config tunes a download. The zero value gives sensible defaults.
type Config struct {
	Connections  int           // parallel connections, default 8
	MaxRetries   int           // failed attempts in a row before a connection gives up; 0 = never
	IdleTimeout  time.Duration // a connection with no data for this long is reopened, default 30s
	SaveInterval time.Duration // how often progress is flushed to disk, default 2s
	MinSplit     int64         // smallest range worth giving its own connection, default 1 MiB
	BackoffMax   time.Duration // longest wait between retries, default 10s
	UserAgent    string
	Client       *http.Client
}

func (c *Config) defaults() {
	if c.Connections <= 0 {
		c.Connections = 8
	}
	if c.Connections > 32 {
		c.Connections = 32
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 30 * time.Second
	}
	if c.SaveInterval <= 0 {
		c.SaveInterval = 2 * time.Second
	}
	if c.MinSplit <= 0 {
		c.MinSplit = 1 << 20
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = 10 * time.Second
	}
	if c.UserAgent == "" {
		c.UserAgent = "keepload"
	}
	if c.Client == nil {
		c.Client = DefaultClient()
	}
}

// DefaultClient is an HTTP client with connect timeouts but no overall
// timeout, since a single response can run for hours.
func DefaultClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 20 * time.Second
	tr.MaxIdleConnsPerHost = 32
	tr.DisableCompression = true
	return &http.Client{Transport: tr}
}

// Request says what to download and where.
type Request struct {
	URL    string
	Header http.Header
	// Output is a file path or an existing directory; empty means the
	// current directory. The server's file name is used for directories.
	Output string
	// SHA256, when set, is checked once the download completes.
	SHA256 string
}

// Progress is a snapshot of a download for display.
type Progress struct {
	Path        string    `json:"path"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	Size        int64     `json:"size"`
	Downloaded  int64     `json:"downloaded"`
	Speed       float64   `json:"speed"`
	Connections int       `json:"connections"`
	Retries     int64     `json:"retries"`
	Resumable   bool      `json:"resumable"`
	Running     bool      `json:"running"`
	Done        bool      `json:"done"`
	Phase       string    `json:"phase"`
	LastError   string    `json:"last_error,omitempty"`
	Segments    []Segment `json:"segments"`
}

var (
	ErrAlreadyRunning = errors.New("download is already running")
	ErrChecksum       = errors.New("SHA-256 checksum does not match")
	errIdle           = errors.New("connection stalled")
	errRangeIgnored   = errors.New("server ignored the requested byte range")
	errRangeMismatch  = errors.New("server sent a different byte range than requested")
)

type diskError struct{ err error }

func (e *diskError) Error() string { return "writing to disk: " + e.err.Error() }
func (e *diskError) Unwrap() error { return e.err }

// Download is one file being downloaded. Its methods are safe to call from
// several goroutines.
type Download struct {
	cfg  Config
	path string // final file path

	mu      sync.Mutex
	st      *State
	phase   string
	lastErr string
	done    bool

	saveMu   sync.Mutex
	f        *os.File
	running  atomic.Bool
	active   atomic.Int32
	retries  atomic.Int64
	received atomic.Int64 // bytes written this session, for speed
	speed    atomic.Uint64

	// wake is closed when data flows again after a failure, so connections
	// waiting out a backoff retry at once instead of sleeping on.
	wakeMu sync.Mutex
	wake   chan struct{}
}

// Open prepares a download: it asks the server about the file, then either
// picks up the partial download already at that path or starts a new one.
func Open(ctx context.Context, req Request, cfg Config) (*Download, error) {
	cfg.defaults()
	info, err := probe(ctx, cfg.Client, req.URL, req.Header, cfg.UserAgent)
	if err != nil {
		return nil, fmt.Errorf("checking the link: %w", err)
	}
	target, err := resolveOutput(req.Output, info.Filename)
	if err != nil {
		return nil, err
	}
	if exists(target + StateSuffix) {
		d, err := Load(target+StateSuffix, cfg)
		if err != nil {
			return nil, err
		}
		if err := d.st.matches(info); err != nil {
			return nil, err
		}
		d.st.URL = req.URL
		if req.Header != nil {
			d.st.Header = req.Header
		}
		if req.SHA256 != "" {
			d.st.SHA256 = strings.ToLower(req.SHA256)
		}
		return d, d.save()
	}
	target = freeName(target, func(p string) bool {
		return exists(p) || exists(p+PartSuffix) || exists(p+StateSuffix)
	})
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, err
	}
	st := &State{
		Version:      stateVersion,
		URL:          req.URL,
		Header:       req.Header,
		Size:         info.Size,
		Resumable:    info.Resumable,
		ETag:         info.ETag,
		LastModified: info.LastModified,
		SHA256:       strings.ToLower(req.SHA256),
		Created:      time.Now().UTC(),
		Segments:     initialSegments(info.Size, info.Resumable, cfg.Connections, cfg.MinSplit),
	}
	d := &Download{cfg: cfg, path: target, st: st}
	return d, d.save()
}

// Load reopens a download from its .keepload state file without contacting
// the server.
func Load(statePath string, cfg Config) (*Download, error) {
	cfg.defaults()
	st, err := readState(statePath)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(strings.TrimSuffix(statePath, StateSuffix))
	if err != nil {
		return nil, err
	}
	return &Download{cfg: cfg, path: abs, st: st}, nil
}

// Path is where the finished file will be.
func (d *Download) Path() string { d.mu.Lock(); defer d.mu.Unlock(); return d.path }

// StatePath is the .keepload file holding the progress.
func (d *Download) StatePath() string { return d.Path() + StateSuffix }

func (d *Download) partPath() string { return d.Path() + PartSuffix }

// Running reports whether Run is in progress.
func (d *Download) Running() bool { return d.running.Load() }

// SetSource points a stopped download at a new link, for example after a
// temporary link expired. The new link must serve the same file.
func (d *Download) SetSource(ctx context.Context, rawURL string, h http.Header) error {
	if d.Running() {
		return ErrAlreadyRunning
	}
	info, err := probe(ctx, d.cfg.Client, rawURL, h, d.cfg.UserAgent)
	if err != nil {
		return fmt.Errorf("checking the new link: %w", err)
	}
	d.mu.Lock()
	if err := d.st.matches(info); err != nil {
		d.mu.Unlock()
		return err
	}
	d.st.URL = rawURL
	if h != nil {
		d.st.Header = h
	}
	if d.st.ETag == "" {
		d.st.ETag = info.ETag
	}
	d.lastErr = ""
	d.mu.Unlock()
	return d.save()
}

// Progress returns a snapshot for display.
func (d *Download) Progress() Progress {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := Progress{
		Path:        d.path,
		Name:        filepath.Base(d.path),
		URL:         d.st.URL,
		Size:        d.st.Size,
		Downloaded:  d.st.downloaded(),
		Connections: int(d.active.Load()),
		Retries:     d.retries.Load(),
		Resumable:   d.st.Resumable,
		Running:     d.running.Load(),
		Done:        d.done,
		Phase:       d.phase,
		LastError:   d.lastErr,
		Segments:    make([]Segment, len(d.st.Segments)),
	}
	if p.Running {
		p.Speed = math.Float64frombits(d.speed.Load())
	}
	if d.done && p.Size >= 0 {
		p.Downloaded = p.Size
	}
	for i, s := range d.st.Segments {
		p.Segments[i] = Segment{Start: s.Start, End: s.End, Pos: s.Pos}
	}
	return p
}

// Run downloads until the file is complete, ctx is cancelled (a pause: the
// progress is saved and Run returns ctx.Err()), or an error occurs that
// retrying cannot fix. Network errors are retried with backoff, forever
// unless Config.MaxRetries is set.
func (d *Download) Run(parent context.Context) error {
	if !d.running.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	defer d.running.Store(false)
	defer d.setPhase("")

	d.mu.Lock()
	if d.done {
		d.mu.Unlock()
		return nil
	}
	d.lastErr = ""
	complete := d.st.complete()
	d.mu.Unlock()

	err := d.run(parent, complete)
	if err != nil && !errors.Is(err, context.Canceled) {
		d.setErr(err)
	}
	return err
}

func (d *Download) run(parent context.Context, complete bool) error {
	if !complete {
		d.setPhase("connecting")
		if err := d.revalidate(parent); err != nil {
			return err
		}
		if err := d.download(parent); err != nil {
			return err
		}
	}
	return d.finish(parent)
}

// revalidate checks, before writing anything, that the link still serves
// the same file, retrying while the network is down.
func (d *Download) revalidate(ctx context.Context) error {
	d.mu.Lock()
	rawURL, h := d.st.URL, d.st.Header
	d.mu.Unlock()
	for attempt := 1; ; attempt++ {
		info, err := probe(ctx, d.cfg.Client, rawURL, h, d.cfg.UserAgent)
		if err == nil {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err := d.st.matches(info); err != nil {
				return err
			}
			if !d.st.Resumable && d.st.downloaded() > 0 {
				// Nothing to continue from: start again.
				for _, s := range d.st.Segments {
					s.Pos = s.Start
				}
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !retryable(err) || (d.cfg.MaxRetries > 0 && attempt >= d.cfg.MaxRetries) {
			return fmt.Errorf("checking the link: %w", err)
		}
		d.noteRetry(err)
		if !sleepCtx(ctx, backoff(attempt, d.cfg.BackoffMax)) {
			return ctx.Err()
		}
	}
}

func (d *Download) download(parent context.Context) error {
	f, err := d.openPart()
	if err != nil {
		return err
	}
	d.saveMu.Lock()
	d.f = f
	d.saveMu.Unlock()
	defer func() {
		d.saveMu.Lock()
		d.f = nil
		d.saveMu.Unlock()
		f.Close()
	}()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	d.setPhase("downloading")

	saverDone := make(chan struct{})
	go d.saver(ctx, saverDone)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	d.mu.Lock()
	n := d.cfg.Connections
	if !d.st.Resumable {
		n = 1
	}
	d.mu.Unlock()
	for range n {
		wg.Go(func() {
			if err := d.worker(ctx); err != nil && !errors.Is(err, context.Canceled) {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				cancel()
			}
		})
	}
	wg.Wait()
	cancel()
	<-saverDone

	saveErr := d.save()
	if firstErr != nil {
		return firstErr
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if saveErr != nil {
		return saveErr
	}
	d.mu.Lock()
	ok := d.st.complete()
	d.mu.Unlock()
	if !ok {
		return errors.New("download stopped before the file was complete")
	}
	return nil
}

// openPart opens the partial file, creating and sizing it the first time.
func (d *Download) openPart() (*os.File, error) {
	part := d.partPath()
	_, statErr := os.Stat(part)
	isNew := errors.Is(statErr, os.ErrNotExist)
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, &diskError{err}
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, &diskError{err}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st.Resumable && d.st.Size > 0 && fi.Size() != d.st.Size {
		// The partial file is missing or was cut short: what the state says
		// was written is gone, so start over rather than keep zeros.
		if fi.Size() != 0 || d.st.downloaded() > 0 {
			for _, s := range d.st.Segments {
				s.Pos = s.Start
			}
		}
		if fi.Size() == 0 {
			makeSparse(f)
		}
		if err := f.Truncate(d.st.Size); err != nil {
			f.Close()
			return nil, &diskError{err}
		}
	} else if isNew && d.st.downloaded() > 0 {
		for _, s := range d.st.Segments {
			s.Pos = s.Start
		}
	}
	return f, nil
}

func (d *Download) worker(ctx context.Context) error {
	buf := make([]byte, 256<<10)
	for {
		seg := d.claimSegment()
		if seg == nil {
			return nil
		}
		err := d.fetchSegment(ctx, seg, buf)
		d.mu.Lock()
		seg.active = false
		d.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// claimSegment hands a worker an unowned unfinished range, or else splits
// the largest range another worker still has left, so fast connections
// help slow ones until the end.
func (d *Download) claimSegment() *Segment {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.st.Segments {
		if !s.active && !s.complete() {
			s.active = true
			return s
		}
	}
	if !d.st.Resumable {
		return nil
	}
	var best *Segment
	var bestRem int64
	for _, s := range d.st.Segments {
		if !s.active || s.End < 0 {
			continue
		}
		if rem := s.End - max(s.Pos, s.claim); rem > bestRem {
			best, bestRem = s, rem
		}
	}
	if best == nil || bestRem < 2*d.cfg.MinSplit {
		return nil
	}
	mid := max(best.Pos, best.claim) + bestRem/2
	ns := &Segment{Start: mid, End: best.End, Pos: mid, active: true}
	best.End = mid
	d.st.Segments = append(d.st.Segments, ns)
	return ns
}

func (d *Download) fetchSegment(ctx context.Context, s *Segment, buf []byte) error {
	failures := 0
	for {
		progressed, err := d.fetchOnce(ctx, s, buf)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !retryable(err) {
			return err
		}
		if progressed {
			failures = 0
		}
		failures++
		if d.cfg.MaxRetries > 0 && failures > d.cfg.MaxRetries {
			return fmt.Errorf("giving up after %d failed attempts: %w", failures, err)
		}
		d.noteRetry(err)
		if !d.sleep(ctx, backoff(failures, d.cfg.BackoffMax)) {
			return ctx.Err()
		}
	}
}

// sleep waits for the backoff, ctx, or data flowing again elsewhere. It
// reports false if ctx ended.
func (d *Download) sleep(ctx context.Context, wait time.Duration) bool {
	d.wakeMu.Lock()
	if d.wake == nil {
		d.wake = make(chan struct{})
	}
	wake := d.wake
	d.wakeMu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-wake:
	}
	return true
}

func (d *Download) wakeAll() {
	d.wakeMu.Lock()
	if d.wake != nil {
		close(d.wake)
		d.wake = nil
	}
	d.wakeMu.Unlock()
}

// fetchOnce makes one request for the rest of a segment and writes what
// arrives. progressed reports whether any bytes were saved.
func (d *Download) fetchOnce(ctx context.Context, s *Segment, buf []byte) (progressed bool, err error) {
	d.mu.Lock()
	if !d.st.Resumable {
		s.Pos = s.Start // without ranges every attempt starts from byte 0
	}
	start, end := s.Pos, s.End
	rawURL, h, resumable, size, etag := d.st.URL, d.st.Header, d.st.Resumable, d.st.Size, d.st.ETag
	d.mu.Unlock()
	if end >= 0 && start >= end {
		return false, nil
	}

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := newRequest(rctx, rawURL, h, d.cfg.UserAgent)
	if err != nil {
		return false, err
	}
	if resumable {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
	}
	// A dropped Wi-Fi often leaves the TCP connection open with nothing
	// arriving; without this watchdog the read would hang for a long time.
	watchdog := time.AfterFunc(d.cfg.IdleTimeout, func() { cancel(errIdle) })
	defer watchdog.Stop()

	d.active.Add(1)
	defer d.active.Add(-1)
	resp, err := d.cfg.Client.Do(req)
	if err != nil {
		return false, cause(rctx, err)
	}
	defer resp.Body.Close()

	if err := checkResponse(resp, resumable, start, size, etag); err != nil {
		return false, err
	}

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			watchdog.Reset(d.cfg.IdleTimeout)
			finished, werr := d.write(s, buf[:n])
			if werr != nil {
				return progressed, werr
			}
			progressed = true
			if finished {
				return true, nil
			}
		}
		if rerr == io.EOF {
			d.mu.Lock()
			defer d.mu.Unlock()
			if s.End < 0 { // size was unknown: the end of the body is the end of the file
				s.End = s.Pos
				d.st.Size = s.Pos
				return true, nil
			}
			if s.Pos >= s.End {
				return true, nil
			}
			return progressed, io.ErrUnexpectedEOF
		}
		if rerr != nil {
			return progressed, cause(rctx, rerr)
		}
	}
}

func checkResponse(resp *http.Response, resumable bool, start, size int64, etag string) error {
	if etag != "" {
		if got := resp.Header.Get("ETag"); got != "" && !sameETag(got, etag) {
			return ErrRemoteChanged
		}
	}
	switch {
	case resumable && resp.StatusCode == http.StatusPartialContent:
		s, _, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || s != start {
			return errRangeMismatch
		}
		if total >= 0 && size >= 0 && total != size {
			return ErrRemoteChanged
		}
		return nil
	case resp.StatusCode == http.StatusOK:
		if resumable && start != 0 {
			return errRangeIgnored
		}
		if size >= 0 && resp.ContentLength >= 0 && resp.ContentLength != size {
			return ErrRemoteChanged
		}
		return nil
	default:
		return &HTTPError{resp.StatusCode, resp.Status}
	}
}

// write stores p at the segment's position, trimmed to the segment end
// (which may have moved because another worker took over its tail).
func (d *Download) write(s *Segment, p []byte) (finished bool, err error) {
	d.mu.Lock()
	n := int64(len(p))
	if s.End >= 0 && s.Pos+n > s.End {
		n = s.End - s.Pos
	}
	off := s.Pos
	s.claim = off + n // a split may not hand out bytes we are writing
	d.mu.Unlock()

	if n > 0 {
		if _, err := d.f.WriteAt(p[:n], off); err != nil {
			return false, &diskError{err}
		}
	}

	d.mu.Lock()
	s.Pos += n
	finished = s.complete()
	recovered := d.lastErr != ""
	d.lastErr = ""
	d.mu.Unlock()
	d.received.Add(n)
	if recovered {
		d.wakeAll()
	}
	return finished, nil
}

// saver flushes progress to disk and measures speed while downloading.
func (d *Download) saver(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	save := time.NewTicker(d.cfg.SaveInterval)
	defer save.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	// Speed over the last 3 seconds: smooth, yet it drops to zero quickly
	// when the network does.
	type sample struct {
		t time.Time
		n int64
	}
	window := []sample{{time.Now(), d.received.Load()}}
	for {
		select {
		case <-ctx.Done():
			d.speed.Store(0)
			return
		case now := <-tick.C:
			window = append(window, sample{now, d.received.Load()})
			if len(window) > 7 {
				window = window[1:]
			}
			first, last := window[0], window[len(window)-1]
			rate := float64(last.n-first.n) / last.t.Sub(first.t).Seconds()
			d.speed.Store(math.Float64bits(rate))
		case <-save.C:
			if err := d.save(); err != nil {
				d.setErr(fmt.Errorf("saving progress: %w", err))
			}
		}
	}
}

// save writes the state file. Positions are read before the data file is
// flushed, so every byte the saved state counts is already on disk.
func (d *Download) save() error {
	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	d.mu.Lock()
	snap := d.st.clone()
	path := d.path
	done := d.done
	d.mu.Unlock()
	if done {
		return nil
	}
	if d.f != nil {
		if err := d.f.Sync(); err != nil {
			return &diskError{err}
		}
	}
	return writeState(path+StateSuffix, snap)
}

// finish checks the file, moves it to its final name and removes the state.
func (d *Download) finish(ctx context.Context) error {
	part := d.partPath()
	d.mu.Lock()
	size, sum := d.st.Size, d.st.SHA256
	d.mu.Unlock()

	if !exists(part) && size == 0 {
		f, err := os.Create(part)
		if err != nil {
			return &diskError{err}
		}
		f.Close()
	}
	if size >= 0 {
		if err := os.Truncate(part, size); err != nil {
			return &diskError{err}
		}
	}
	if sum != "" {
		d.setPhase("verifying")
		got, err := fileSHA256(ctx, part)
		if err != nil {
			return err
		}
		if got != sum {
			return fmt.Errorf("%w: expected %s, got %s", ErrChecksum, sum, got)
		}
	}

	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	d.mu.Lock()
	target := freeName(d.path, exists)
	d.mu.Unlock()
	if err := renameRetry(part, target); err != nil {
		return &diskError{err}
	}
	d.mu.Lock()
	oldState := d.path + StateSuffix
	d.path = target
	d.done = true
	d.mu.Unlock()
	_ = os.Remove(oldState)
	return nil
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

func (d *Download) setPhase(p string) {
	d.mu.Lock()
	d.phase = p
	d.mu.Unlock()
}

func (d *Download) setErr(err error) {
	d.mu.Lock()
	d.lastErr = err.Error()
	d.mu.Unlock()
}

func (d *Download) noteRetry(err error) {
	d.retries.Add(1)
	d.setErr(fmt.Errorf("%s; retrying automatically", describe(err)))
}

// describe turns common network failures into plain words.
func describe(err error) string {
	var dnsErr *net.DNSError
	var opErr *net.OpError
	var he *HTTPError
	switch {
	case errors.Is(err, errIdle):
		return "connection stalled (no data arriving)"
	case errors.As(err, &dnsErr):
		return "cannot look up " + dnsErr.Name + " (no internet connection?)"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "cannot reach the server (no internet connection, or the server is down)"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &opErr):
		return "connection dropped"
	case errors.As(err, &he):
		return he.Error()
	case errors.Is(err, errRangeIgnored), errors.Is(err, errRangeMismatch):
		return err.Error()
	}
	return "network error: " + err.Error()
}

func retryable(err error) bool {
	var he *HTTPError
	var de *diskError
	switch {
	case errors.As(err, &he):
		return he.Temporary()
	case errors.As(err, &de),
		errors.Is(err, ErrRemoteChanged),
		errors.Is(err, ErrNoLongerResumable),
		errors.Is(err, context.Canceled):
		return false
	}
	// Network errors, resets, stalls and short reads are all worth retrying.
	return true
}

func cause(ctx context.Context, err error) error {
	if c := context.Cause(ctx); errors.Is(c, errIdle) {
		return errIdle
	}
	return err
}

func backoff(attempt int, limit time.Duration) time.Duration {
	d := 500 * time.Millisecond << min(attempt-1, 10)
	if d > limit {
		d = limit
	}
	// ±20% jitter so connections do not retry in lockstep.
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
