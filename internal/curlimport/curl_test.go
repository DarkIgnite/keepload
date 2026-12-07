package curlimport

import "testing"

func TestParseBash(t *testing.T) {
	in := `curl 'https://panel.example.com/backup/download?id=42&token=abc' \
  -H 'accept: text/html,application/xhtml+xml' \
  -H 'cookie: session=xyz; theme=dark' \
  -H $'x-note: it\'s fine' \
  -b 'extra=1' \
  -H 'range: bytes=0-' \
  --compressed`
	r, err := Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://panel.example.com/backup/download?id=42&token=abc" {
		t.Errorf("URL = %q", r.URL)
	}
	if got := r.Header.Get("Cookie"); got != "session=xyz; theme=dark; extra=1" {
		t.Errorf("Cookie = %q", got)
	}
	if got := r.Header.Get("X-Note"); got != "it's fine" {
		t.Errorf("X-Note = %q", got)
	}
	if got := r.Header.Get("Accept"); got != "text/html,application/xhtml+xml" {
		t.Errorf("Accept = %q", got)
	}
}

func TestParseCmd(t *testing.T) {
	in := "curl ^\"https://cdn.example.com/f.tar.gz?sig=a^%^3Db^\" ^\r\n" +
		"  -H ^\"accept: */*^\" ^\r\n" +
		"  -H ^\"cookie: a=1; b=^\\^\"q^\\^\"^\" ^\r\n" +
		"  -H ^\"user-agent: Mozilla/5.0^\""
	r, err := Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://cdn.example.com/f.tar.gz?sig=a%3Db" {
		t.Errorf("URL = %q", r.URL)
	}
	if got := r.Header.Get("Cookie"); got != `a=1; b="q"` {
		t.Errorf("Cookie = %q", got)
	}
	if got := r.Header.Get("User-Agent"); got != "Mozilla/5.0" {
		t.Errorf("User-Agent = %q", got)
	}
}

func TestParsePlainURL(t *testing.T) {
	r, err := Parse("  https://example.com/a.iso\n")
	if err != nil || r.URL != "https://example.com/a.iso" {
		t.Fatalf("Parse = %+v, %v", r, err)
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{
		"",
		"curl 'https://x' --data-raw 'a=1'",
		"curl -X POST https://x",
		"curl 'https://x",
		"hello world",
		"curl -b cookies.txt https://x",
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) succeeded, want an error", in)
		}
	}
}

func TestParseBasicAuth(t *testing.T) {
	r, err := Parse(`curl -u admin:secret -L -o out.bin https://x/y`)
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://x/y" || r.Header.Get("Authorization") != "Basic YWRtaW46c2VjcmV0" {
		t.Errorf("got %q %q", r.URL, r.Header.Get("Authorization"))
	}
}
