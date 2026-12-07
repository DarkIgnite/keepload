package engine

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// ErrRemoteChanged means the file behind the link is not the one the
// partial download belongs to, so the bytes on disk cannot be reused.
var ErrRemoteChanged = errors.New("the file on the server is different from the one being downloaded, so it cannot be resumed")

// ErrNoLongerResumable means the server used to accept Range requests for
// this download but no longer does.
var ErrNoLongerResumable = errors.New("the server no longer supports resuming (HTTP Range requests) for this file")

// HTTPError is a response status the download cannot continue with.
type HTTPError struct {
	Code   int
	Status string
}

func (e *HTTPError) Error() string {
	msg := "server answered " + e.Status
	switch e.Code {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg += " (the link may have expired or need a login: refresh the link, or import it again as cURL)"
	case http.StatusNotFound, http.StatusGone:
		msg += " (the link may have expired: refresh the link)"
	}
	return msg
}

// Temporary reports whether retrying the same request may succeed.
func (e *HTTPError) Temporary() bool {
	return e.Code == http.StatusRequestTimeout || e.Code == http.StatusTooManyRequests || e.Code >= 500
}

// remoteInfo is what a probe learns about the file behind a link.
type remoteInfo struct {
	Size         int64 // -1 when the server does not say
	Resumable    bool  // the server honours Range requests
	ETag         string
	LastModified string
	Filename     string
}

// headers the engine sets itself; copying them from a pasted request would
// break ranged or uncompressed transfers.
var managedHeaders = []string{
	"Range", "If-Range", "Accept-Encoding", "Content-Length", "Host", "Connection",
	"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "Upgrade",
}

func newRequest(ctx context.Context, rawURL string, h http.Header, ua string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return nil, fmt.Errorf("only http and https links are supported, got %q", req.URL.Scheme)
	}
	for k, v := range h {
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	for _, k := range managedHeaders {
		req.Header.Del(k)
	}
	// Ask for the raw bytes: a compressed body cannot be resumed by offset.
	req.Header.Set("Accept-Encoding", "identity")
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", ua)
	}
	return req, nil
}

// probe asks for the first byte of the file. Unlike HEAD, this works with
// presigned links that are only valid for GET, and it shows directly whether
// ranges are honoured.
func probe(ctx context.Context, client *http.Client, rawURL string, h http.Header, ua string) (*remoteInfo, error) {
	req, err := newRequest(ctx, rawURL, h, ua)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	info := &remoteInfo{
		Size:         -1,
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		Filename:     filenameFrom(resp),
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, _, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if ok && start == 0 && total >= 0 {
			info.Size = total
			info.Resumable = true
		}
	case http.StatusOK:
		info.Size = resp.ContentLength
	case http.StatusRequestedRangeNotSatisfiable:
		// An empty file has no byte 0: "bytes */0".
		if _, _, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok && total == 0 {
			info.Size = 0
			info.Resumable = true
		} else {
			return nil, &HTTPError{resp.StatusCode, resp.Status}
		}
	default:
		return nil, &HTTPError{resp.StatusCode, resp.Status}
	}
	return info, nil
}

// parseContentRange parses "bytes 100-199/1000". total is -1 for "/*".
func parseContentRange(v string) (start, end, total int64, ok bool) {
	v = strings.TrimSpace(v)
	unit, rest, found := strings.Cut(v, " ")
	if !found || !strings.EqualFold(unit, "bytes") {
		return 0, 0, 0, false
	}
	rng, tot, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	total = -1
	if tot != "*" {
		t, err := strconv.ParseInt(tot, 10, 64)
		if err != nil || t < 0 {
			return 0, 0, 0, false
		}
		total = t
	}
	if rng == "*" {
		return -1, -1, total, true
	}
	a, b, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(a, 10, 64)
	e, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return 0, 0, 0, false
	}
	return s, e, total, true
}

func filenameFrom(resp *http.Response) string {
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if name := sanitizeFilename(params["filename"]); name != "" {
				return name
			}
		}
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if name := sanitizeFilename(path.Base(resp.Request.URL.Path)); name != "" {
			return name
		}
	}
	return "download"
}

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// sanitizeFilename turns a server-supplied name into a safe base name for
// any OS. It returns "" when nothing usable is left.
func sanitizeFilename(name string) string {
	// Servers send both kinds of separator; keep only the last element.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"|?*`, r) {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	name = strings.Trim(b.String(), " .")
	if name == "" {
		return ""
	}
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if reservedNames[stem] {
		name = "_" + name
	}
	if len(name) > 200 {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = strings.ToValidUTF8(name[:200-len(ext)], "") + ext
	}
	return name
}

func sameETag(a, b string) bool {
	return strings.TrimPrefix(a, "W/") == strings.TrimPrefix(b, "W/")
}
