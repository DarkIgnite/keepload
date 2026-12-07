package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func doJSON(t *testing.T, method, url, body string, hdr map[string]string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestPairingFlow(t *testing.T) {
	srv := newPairedServer(t)
	ext := map[string]string{"Origin": "chrome-extension://abcdefghijklmnopabcdefghijklmnop"}
	page := map[string]string{"Origin": srv.URL, "Sec-Fetch-Site": "same-origin"}

	// Web pages cannot ask to pair.
	for _, origin := range []string{"https://evil.example", srv.URL, ""} {
		h := map[string]string{}
		if origin != "" {
			h["Origin"] = origin
		}
		if c := doJSON(t, "POST", srv.URL+"/api/pair", `{}`, h, nil); c != http.StatusForbidden {
			t.Errorf("pair from origin %q: %d, want 403", origin, c)
		}
	}

	var start struct{ ID string }
	if c := doJSON(t, "POST", srv.URL+"/api/pair", `{"browser":"Google Chrome"}`, ext, &start); c != 200 || start.ID == "" {
		t.Fatalf("pair: %d %+v", c, start)
	}
	var st struct{ Status, Token string }
	doJSON(t, "GET", srv.URL+"/api/pair/"+start.ID, "", ext, &st)
	if st.Status != "pending" || st.Token != "" {
		t.Fatalf("before answer: %+v", st)
	}

	// The page sees the request; extensions do not.
	var list []pairRequest
	doJSON(t, "GET", srv.URL+"/api/pair", "", page, &list)
	if len(list) != 1 || list[0].Browser != "Google Chrome" {
		t.Fatalf("pending list: %+v", list)
	}
	if c := doJSON(t, "GET", srv.URL+"/api/pair", "", map[string]string{"Origin": ext["Origin"]}, nil); c != http.StatusForbidden {
		t.Errorf("list from extension: %d, want 403", c)
	}

	// Nobody but the page may approve: not an unpaired extension, not a
	// paired one, not another site.
	approve := srv.URL + "/api/pair/" + start.ID + "/approve"
	for name, h := range map[string]map[string]string{
		"extension":        ext,
		"paired extension": {"Origin": ext["Origin"], TokenHeader: testToken},
		"other site":       {"Origin": "https://evil.example"},
		"no origin":        {},
	} {
		if c := doJSON(t, "POST", approve, `{}`, h, nil); c != http.StatusForbidden {
			t.Errorf("approve by %s: %d, want 403", name, c)
		}
	}
	if c := doJSON(t, "POST", approve, `{}`, page, nil); c != 200 {
		t.Fatalf("approve by page: %d", c)
	}

	doJSON(t, "GET", srv.URL+"/api/pair/"+start.ID, "", ext, &st)
	if st.Status != "approved" || st.Token != testToken {
		t.Fatalf("after approve: %+v", st)
	}
	// The token is handed out once.
	if c := doJSON(t, "GET", srv.URL+"/api/pair/"+start.ID, "", ext, nil); c != http.StatusNotFound {
		t.Errorf("second read: %d, want 404", c)
	}
}

func TestPairingDenied(t *testing.T) {
	srv := newPairedServer(t)
	ext := map[string]string{"Origin": "chrome-extension://abc"}
	var start struct{ ID string }
	doJSON(t, "POST", srv.URL+"/api/pair", `{}`, ext, &start)
	if c := doJSON(t, "POST", srv.URL+"/api/pair/"+start.ID+"/deny", `{}`, map[string]string{"Origin": srv.URL}, nil); c != 200 {
		t.Fatalf("deny: %d", c)
	}
	var st struct{ Status, Token string }
	doJSON(t, "GET", srv.URL+"/api/pair/"+start.ID, "", ext, &st)
	if st.Status != "denied" || st.Token != "" {
		t.Fatalf("after deny: %+v", st)
	}
}

func TestPairingLimit(t *testing.T) {
	srv := newPairedServer(t)
	ext := map[string]string{"Origin": "chrome-extension://abc"}
	for i := range maxPendingPair {
		if c := doJSON(t, "POST", srv.URL+"/api/pair", `{}`, ext, nil); c != 200 {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	if c := doJSON(t, "POST", srv.URL+"/api/pair", `{}`, ext, nil); c != http.StatusTooManyRequests {
		t.Errorf("over the limit: %d, want 429", c)
	}
}
