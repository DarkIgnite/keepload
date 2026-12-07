package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DarkIgnite/keepload/internal/engine"
	"github.com/DarkIgnite/keepload/internal/manager"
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
	data := bytes.Repeat([]byte("keepload!"), 300_000)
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

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

func newPairedServer(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	m, err := manager.New(filepath.Join(dir, "reg.json"), engine.Config{Connections: 4, MinSplit: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Shutdown)
	s := New(m, dir, "test")
	s.SetExtensionToken(testToken)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, url string, body string, hdr map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestExtensionToken(t *testing.T) {
	srv := newPairedServer(t)
	ext := "chrome-extension://abcdefghijklmnopabcdefghijklmnop"
	add := srv.URL + "/api/downloads"
	bad := `{"input":""}` // fails after the guard with 400, so 400 means "let through"

	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"extension with token", map[string]string{"Origin": ext, TokenHeader: testToken, "Sec-Fetch-Site": "none"}, http.StatusBadRequest},
		{"extension without token", map[string]string{"Origin": ext}, http.StatusForbidden},
		{"extension with wrong token", map[string]string{"Origin": ext, TokenHeader: "nope"}, http.StatusForbidden},
		{"website with wrong token", map[string]string{"Origin": "https://evil.example", TokenHeader: "nope"}, http.StatusForbidden},
		{"website with the right token", map[string]string{"Origin": "https://evil.example", TokenHeader: testToken}, http.StatusForbidden},
		{"website, cross-site", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"token but foreign Host", map[string]string{"Origin": ext, TokenHeader: testToken, "Host": "evil.example:7878"}, http.StatusForbidden},
		{"local tool with token", map[string]string{TokenHeader: testToken}, http.StatusBadRequest},
	}
	for _, c := range cases {
		if got := do(t, "POST", add, bad, c.hdr); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	// The token only opens the API, not the UI files.
	if got := do(t, "GET", srv.URL+"/", "", map[string]string{TokenHeader: testToken}); got != http.StatusForbidden {
		t.Errorf("token on UI path: %d, want 403", got)
	}
}

func TestExtensionTokenDisabled(t *testing.T) {
	srv, _ := newTestServer(t) // no token set
	got := do(t, "POST", srv.URL+"/api/downloads", `{"input":""}`, map[string]string{
		"Origin": "chrome-extension://x", TokenHeader: "",
	})
	if got != http.StatusForbidden {
		t.Errorf("extension origin with no token configured: %d, want 403", got)
	}
	got = do(t, "POST", srv.URL+"/api/downloads", `{"input":""}`, map[string]string{TokenHeader: "anything"})
	if got != http.StatusForbidden {
		t.Errorf("any token with pairing disabled: %d, want 403", got)
	}
}

func TestTokenEndpoint(t *testing.T) {
	srv := newPairedServer(t)
	u := srv.URL + "/api/extension/token"
	// The UI's own page may read it.
	resp, err := func() (*http.Response, error) {
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		return http.DefaultClient.Do(req)
	}()
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Token string }
	_ = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if resp.StatusCode != 200 || got.Token != testToken {
		t.Fatalf("own page: %s %q", resp.Status, got.Token)
	}
	// Nobody else may, including extensions (they must be paired by hand).
	for name, hdr := range map[string]map[string]string{
		"other site":   {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"},
		"extension":    {"Origin": "chrome-extension://abc", "Sec-Fetch-Site": "none"},
		"same-site":    {"Sec-Fetch-Site": "same-site"},
		"foreign Host": {"Host": "evil.example:7878"},
	} {
		if c := do(t, "GET", u, "", hdr); c != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, c)
		}
	}
}

func TestAddWithURLAndHeaders(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 100_000)
	// The download keeps running after the add request returns, so the
	// handler runs on other goroutines while the test reads these.
	var mu sync.Mutex
	var gotCookie, gotUA, gotRef string
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotCookie, gotUA, gotRef = r.Header.Get("Cookie"), r.Header.Get("User-Agent"), r.Header.Get("Referer")
		mu.Unlock()
		if r.Header.Get("Cookie") != "session=abc" {
			http.Error(w, "login required", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer files.Close()
	srv := newPairedServer(t)

	body, _ := json.Marshal(map[string]any{
		"url": files.URL + "/backup.tar.gz",
		"headers": map[string]string{
			"Cookie": "session=abc", "User-Agent": "Mozilla/5.0 test", "Referer": "https://panel.example/",
		},
	})
	c := do(t, "POST", srv.URL+"/api/downloads", string(body), map[string]string{
		"Origin": "chrome-extension://abc", TokenHeader: testToken,
	})
	if c != 200 {
		t.Fatalf("add: %d", c)
	}
	mu.Lock()
	if gotCookie != "session=abc" || gotUA != "Mozilla/5.0 test" || gotRef != "https://panel.example/" {
		t.Errorf("headers not passed: cookie=%q ua=%q ref=%q", gotCookie, gotUA, gotRef)
	}
	mu.Unlock()

	for _, b := range []string{
		`{"url":"file:///etc/passwd"}`,
		`{"url":"https://x.example/","headers":{"X":"a\r\nHost: evil"}}`,
	} {
		if c := do(t, "POST", srv.URL+"/api/downloads", b, map[string]string{TokenHeader: testToken}); c != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", b, c)
		}
	}
}

func TestLoadOrCreateToken(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keepload", "extension-token")
	a, err := LoadOrCreateToken(p)
	if err != nil || len(a) < 32 {
		t.Fatalf("create: %q %v", a, err)
	}
	b, err := LoadOrCreateToken(p)
	if err != nil || a != b {
		t.Fatalf("reload gave %q, want %q (%v)", b, a, err)
	}
}
