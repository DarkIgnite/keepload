package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const stateVersion = 1

// File name suffixes next to the final path.
const (
	PartSuffix  = ".part"
	StateSuffix = ".keepload"
)

// Segment is one byte range of the file. [Start, End) is the range,
// Pos is the next byte to write. End is -1 while the size is unknown.
type Segment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Pos   int64 `json:"pos"`

	active bool  // a worker owns it
	claim  int64 // bytes up to here are being written right now
}

func (s *Segment) complete() bool { return s.End >= 0 && s.Pos >= s.End }

// State is everything needed to continue a download after a restart. It is
// written next to the partial file as <name>.keepload.
type State struct {
	Version      int         `json:"version"`
	URL          string      `json:"url"`
	Header       http.Header `json:"header,omitempty"`
	Size         int64       `json:"size"`
	Resumable    bool        `json:"resumable"`
	ETag         string      `json:"etag,omitempty"`
	LastModified string      `json:"last_modified,omitempty"`
	SHA256       string      `json:"sha256,omitempty"`
	Created      time.Time   `json:"created"`
	Segments     []*Segment  `json:"segments"`
}

// matches checks that the file behind a link is the same one the state
// belongs to.
func (s *State) matches(info *remoteInfo) error {
	if s.Size >= 0 && info.Size >= 0 && s.Size != info.Size {
		return fmt.Errorf("%w (size was %d bytes, the server now reports %d)", ErrRemoteChanged, s.Size, info.Size)
	}
	if s.ETag != "" && info.ETag != "" && !sameETag(s.ETag, info.ETag) {
		return fmt.Errorf("%w (ETag changed from %s to %s)", ErrRemoteChanged, s.ETag, info.ETag)
	}
	if s.Resumable && !info.Resumable && s.downloaded() > 0 {
		return ErrNoLongerResumable
	}
	return nil
}

func (s *State) downloaded() int64 {
	var n int64
	for _, seg := range s.Segments {
		n += seg.Pos - seg.Start
	}
	return n
}

func (s *State) complete() bool {
	for _, seg := range s.Segments {
		if !seg.complete() {
			return false
		}
	}
	return true
}

func (s *State) clone() *State {
	c := *s
	c.Segments = make([]*Segment, len(s.Segments))
	for i, seg := range s.Segments {
		c.Segments[i] = &Segment{Start: seg.Start, End: seg.End, Pos: seg.Pos}
	}
	return &c
}

// initialSegments splits a file into up to n equal ranges of at least minSplit.
func initialSegments(size int64, resumable bool, n int, minSplit int64) []*Segment {
	if size == 0 {
		return nil
	}
	if !resumable || size < 0 {
		return []*Segment{{Start: 0, End: size, Pos: 0}}
	}
	if int64(n) > size/minSplit {
		n = int(max(1, size/minSplit))
	}
	segs := make([]*Segment, 0, n)
	step := size / int64(n)
	for i := range n {
		start := int64(i) * step
		end := start + step
		if i == n-1 {
			end = size
		}
		segs = append(segs, &Segment{Start: start, End: end, Pos: start})
	}
	return segs
}

func writeState(path string, st *State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return renameRetry(tmp, path)
}

func readState(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if st.Version != stateVersion {
		return nil, fmt.Errorf("%s was written by an incompatible version of keepload", path)
	}
	for _, seg := range st.Segments {
		if seg.Pos < seg.Start || (seg.End >= 0 && (seg.Pos > seg.End || seg.Start > seg.End)) {
			return nil, fmt.Errorf("%s is damaged", path)
		}
	}
	return &st, nil
}

// renameRetry renames, retrying briefly: on Windows, antivirus and sync
// tools often hold a just-written file open for a moment.
func renameRetry(from, to string) error {
	var err error
	for i := range 10 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 50 * time.Millisecond)
	}
	return err
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

// resolveOutput picks the final path from what the user asked for and the
// name the server suggested.
func resolveOutput(output, suggested string) (string, error) {
	if output == "" {
		output = "."
	}
	if strings.HasSuffix(output, "/") || strings.HasSuffix(output, `\`) {
		output = filepath.Join(output, suggested)
	} else if fi, err := os.Stat(output); err == nil && fi.IsDir() {
		output = filepath.Join(output, suggested)
	}
	return filepath.Abs(output)
}

// freeName returns p, or "name (2).ext", "name (3).ext"... for the first
// name that taken() reports as free.
func freeName(p string, taken func(string) bool) string {
	if !taken(p) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 2; ; i++ {
		c := base + " (" + strconv.Itoa(i) + ")" + ext
		if !taken(c) {
			return c
		}
	}
}
