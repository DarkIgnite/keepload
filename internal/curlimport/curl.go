// Package curlimport turns a "Copy as cURL" command from a browser's
// developer tools into a URL and headers, so downloads that need the
// browser's cookies or login keep working outside the browser.
package curlimport

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Request is the link and headers taken from a cURL command.
type Request struct {
	URL    string
	Header http.Header
}

// options that take a value but do not matter for a download
var ignoredWithValue = map[string]bool{
	"-o": true, "--output": true, "--connect-timeout": true, "-m": true, "--max-time": true,
	"--retry": true, "--retry-delay": true, "-x": true, "--proxy": true, "-w": true,
	"--write-out": true, "-r": true, "--range": true, "--limit-rate": true, "-C": true,
	"--continue-at": true, "--cacert": true, "--resolve": true, "--interface": true,
}

// Parse reads a cURL command in bash, cmd (Windows) or plain form. Input
// that is just a link is returned as is.
func Parse(input string) (*Request, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("empty input")
	}
	if !looksLikeCurl(input) {
		if strings.ContainsAny(input, " \t\r\n") {
			return nil, errors.New("paste a link, or a command copied with \"Copy as cURL\"")
		}
		return &Request{URL: input, Header: http.Header{}}, nil
	}
	if strings.Contains(input, `^"`) || strings.Contains(input, "^\n") || strings.Contains(input, "^\r\n") {
		input = unescapeCmd(input)
	}
	args, err := split(input)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 || !isCurl(args[0]) {
		return nil, errors.New("not a curl command")
	}

	req := &Request{Header: http.Header{}}
	var cookies []string
	next := func(i *int, name string) (string, error) {
		*i++
		if *i >= len(args) {
			return "", fmt.Errorf("%s needs a value", name)
		}
		return args[*i], nil
	}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-H" || a == "--header":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			name, value, ok := strings.Cut(v, ":")
			if !ok {
				continue
			}
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			if strings.EqualFold(name, "cookie") {
				cookies = append(cookies, value)
			} else if name != "" {
				req.Header.Add(name, value)
			}
		case a == "-b" || a == "--cookie":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			if !strings.Contains(v, "=") {
				return nil, errors.New("cookie files (-b <file>) are not supported; paste the cookie text instead")
			}
			cookies = append(cookies, v)
		case a == "-A" || a == "--user-agent":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			req.Header.Set("User-Agent", v)
		case a == "-e" || a == "--referer":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Referer", v)
		case a == "-u" || a == "--user":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(v)))
		case a == "--url":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			req.URL = v
		case a == "-X" || a == "--request":
			v, err := next(&i, a)
			if err != nil {
				return nil, err
			}
			if !strings.EqualFold(v, "GET") {
				return nil, fmt.Errorf("only GET downloads are supported, this command uses %s", v)
			}
		case strings.HasPrefix(a, "--data") || a == "-d" || a == "-F" || a == "--form" || a == "-T" || a == "--upload-file":
			return nil, errors.New("this request sends data (POST); only plain GET downloads are supported")
		case ignoredWithValue[a]:
			i++
		case strings.HasPrefix(a, "-"):
			// a flag without a value, such as --compressed or -L
		default:
			if req.URL == "" || !isHTTP(req.URL) && isHTTP(a) {
				req.URL = a
			}
		}
	}
	if req.URL == "" {
		return nil, errors.New("no URL found in the curl command")
	}
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	return req, nil
}

func looksLikeCurl(s string) bool {
	first := strings.ToLower(strings.TrimLeft(s, `^"' `))
	return strings.HasPrefix(first, "curl ") || strings.HasPrefix(first, "curl.exe ") ||
		strings.HasPrefix(first, "curl\t") || strings.HasPrefix(first, "curl\n")
}

func isCurl(s string) bool {
	s = strings.ToLower(s)
	return s == "curl" || s == "curl.exe"
}

func isHTTP(s string) bool {
	s = strings.ToLower(s)
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// unescapeCmd undoes cmd.exe escaping as written by "Copy as cURL (cmd)":
// ^X is a literal X and ^ at a line end continues the line. The result is
// then quoted like a bash command.
func unescapeCmd(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] != '^' || i+1 >= len(rs) {
			b.WriteRune(rs[i])
			continue
		}
		i++
		switch {
		case rs[i] == '\n':
			b.WriteRune(' ')
		case rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n':
			i++
			b.WriteRune(' ')
		default:
			b.WriteRune(rs[i])
		}
	}
	return b.String()
}

// split breaks a command line into words the way a POSIX shell would,
// including $'...' strings that Chrome emits for special characters.
func split(s string) ([]string, error) {
	var (
		args  []string
		cur   strings.Builder
		inArg bool
	)
	rs := []rune(s)
	flush := func() {
		if inArg {
			args = append(args, cur.String())
			cur.Reset()
			inArg = false
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			flush()
		case r == '\\':
			if i+1 < len(rs) {
				i++
				if rs[i] == '\n' {
					continue // line continuation
				}
				if rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
					i++
					continue
				}
				cur.WriteRune(rs[i])
				inArg = true
			}
		case r == '\'':
			inArg = true
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				cur.WriteRune(rs[j])
				j++
			}
			if j >= len(rs) {
				return nil, errors.New("unclosed ' quote")
			}
			i = j
		case r == '$' && i+1 < len(rs) && rs[i+1] == '\'':
			inArg = true
			j := i + 2
			for ; j < len(rs) && rs[j] != '\''; j++ {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
					switch rs[j] {
					case 'n':
						cur.WriteRune('\n')
					case 't':
						cur.WriteRune('\t')
					case 'r':
						cur.WriteRune('\r')
					default:
						cur.WriteRune(rs[j])
					}
					continue
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, errors.New("unclosed $' quote")
			}
			i = j
		case r == '"':
			inArg = true
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) && strings.ContainsRune("\"\\$`\n", rs[j+1]) {
					j++
					if rs[j] == '\n' {
						continue
					}
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, errors.New(`unclosed " quote`)
			}
			i = j
		default:
			cur.WriteRune(r)
			inArg = true
		}
	}
	flush()
	return args, nil
}
