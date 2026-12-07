// Command lanjut is a download manager that keeps going when the network
// drops: parallel connections, automatic retries, and resume after restarts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ryanfadhila/lanjut/internal/curlimport"
	"github.com/ryanfadhila/lanjut/internal/engine"
	"github.com/ryanfadhila/lanjut/internal/manager"
	"github.com/ryanfadhila/lanjut/internal/server"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

const usage = `lanjut %s — downloads that survive a dropped connection

Usage:
  lanjut                       open the web UI (same as "lanjut ui")
  lanjut ui [-addr host:port] [-no-open]
  lanjut get [options] <link>  download in this terminal
  lanjut resume <file.lanjut>  continue a download from its progress file
  lanjut version

Options for get:
  -o path        file or folder to save to (default: current folder)
  -c n           parallel connections (default 8)
  -H "K: V"      extra request header, can repeat
  -curl file     read the link and headers from a "Copy as cURL" command
                 saved in a file ("-" reads it from standard input)
  -sha256 hex    check the finished file against this SHA-256
  -retries n     give up after n failed attempts in a row (default 0: never)

Press Ctrl+C to pause; run the same command again to continue.
`

func main() {
	args := os.Args[1:]
	cmd := "ui"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "ui":
		err = cmdUI(args)
	case "get":
		err = cmdGet(args)
	case "resume":
		err = cmdResume(args)
	case "version", "--version":
		fmt.Println("lanjut", version)
	case "help", "-h", "--help":
		fmt.Printf(usage, version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

type headerFlags []string

func (h *headerFlags) String() string     { return strings.Join(*h, ", ") }
func (h *headerFlags) Set(v string) error { *h = append(*h, v); return nil }

// parseInterleaved lets flags come before or after the positional argument.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func cmdGet(args []string) error {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	out := fs.String("o", "", "")
	conns := fs.Int("c", 8, "")
	curlFile := fs.String("curl", "", "")
	sum := fs.String("sha256", "", "")
	retries := fs.Int("retries", 0, "")
	var headers headerFlags
	fs.Var(&headers, "H", "")
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, version) }
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}

	var req engine.Request
	switch {
	case *curlFile != "":
		var data []byte
		if *curlFile == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else {
			data, err = os.ReadFile(*curlFile)
		}
		if err != nil {
			return err
		}
		src, err := curlimport.Parse(string(data))
		if err != nil {
			return err
		}
		req.URL, req.Header = src.URL, src.Header
	case len(pos) == 1:
		req.URL, req.Header = pos[0], http.Header{}
	default:
		return errors.New(`give one link, or -curl <file> (see "lanjut help")`)
	}
	for _, h := range headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			return fmt.Errorf("header %q should look like \"Name: value\"", h)
		}
		req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	req.Output, req.SHA256 = *out, *sum

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := engine.Config{Connections: *conns, MaxRetries: *retries, UserAgent: "lanjut/" + version}
	fmt.Println("Checking the link…")
	d, err := engine.Open(ctx, req, cfg)
	if err != nil {
		return err
	}
	return runInTerminal(ctx, d)
}

func cmdResume(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: lanjut resume <file.lanjut>")
	}
	path := args[0]
	if !strings.HasSuffix(path, engine.StateSuffix) {
		path += engine.StateSuffix
	}
	d, err := engine.Load(path, engine.Config{UserAgent: "lanjut/" + version})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runInTerminal(ctx, d)
}

func runInTerminal(ctx context.Context, d *engine.Download) error {
	p := d.Progress()
	fmt.Printf("Saving to %s\n", p.Path)
	if p.Downloaded > 0 {
		fmt.Printf("Continuing from %s\n", humanBytes(p.Downloaded))
	}
	if !p.Resumable {
		fmt.Println("Warning: this server does not support resuming. If the connection drops, the download starts again from the beginning.")
	}

	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	width := 0
	for {
		select {
		case err := <-done:
			fmt.Printf("\r%s\r", strings.Repeat(" ", width))
			switch {
			case err == nil:
				p := d.Progress()
				fmt.Printf("Done: %s (%s)\n", p.Path, humanBytes(p.Size))
				return nil
			case errors.Is(err, context.Canceled):
				fmt.Printf("Paused at %s. Run the same command again, or:\n  lanjut resume %q\n",
					humanBytes(d.Progress().Downloaded), d.StatePath())
				return nil
			default:
				if errors.Is(err, engine.ErrRemoteChanged) || isHTTPError(err) {
					fmt.Fprintf(os.Stderr, "Progress is saved. With a fresh link for the same file, run:\n  lanjut get -o %q <new link>\n", d.Path())
				}
				return err
			}
		case <-tick.C:
			line := progressLine(d.Progress())
			pad := max(width-len(line), 0)
			width = len(line)
			fmt.Printf("\r%s%s", line, strings.Repeat(" ", pad))
		}
	}
}

func isHTTPError(err error) bool {
	var he *engine.HTTPError
	return errors.As(err, &he)
}

func progressLine(p engine.Progress) string {
	var b strings.Builder
	if p.Size > 0 {
		fmt.Fprintf(&b, "%5.1f%%  ", float64(p.Downloaded)/float64(p.Size)*100)
		fmt.Fprintf(&b, "%s / %s", humanBytes(p.Downloaded), humanBytes(p.Size))
	} else {
		b.WriteString(humanBytes(p.Downloaded))
	}
	fmt.Fprintf(&b, "  %s/s", humanBytes(int64(p.Speed)))
	if p.Speed > 0 && p.Size > 0 {
		fmt.Fprintf(&b, "  ETA %s", humanDuration(float64(p.Size-p.Downloaded)/p.Speed))
	}
	fmt.Fprintf(&b, "  [%d conn]", p.Connections)
	if p.LastError != "" && p.Speed < 1 {
		msg := p.LastError
		if len(msg) > 60 {
			msg = msg[:57] + "..."
		}
		b.WriteString("  " + msg)
	}
	return b.String()
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func humanDuration(s float64) string {
	d := time.Duration(s) * time.Second
	if d >= time.Hour {
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

func cmdUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7878", "")
	noOpen := fs.Bool("no-open", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("the UI only listens on this computer (127.0.0.1 or localhost)")
	}
	url := "http://" + *addr

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		if alreadyRunning(url) {
			fmt.Println("lanjut is already running at", url)
			if !*noOpen {
				openBrowser(url)
			}
			return nil
		}
		return err
	}

	confDir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	m, err := manager.New(filepath.Join(confDir, "lanjut", "downloads.json"),
		engine.Config{UserAgent: "lanjut/" + version})
	if err != nil {
		return err
	}
	api := server.New(m, defaultDownloadDir(), version)
	if tok, err := server.LoadOrCreateToken(filepath.Join(confDir, "lanjut", "extension-token")); err != nil {
		fmt.Fprintln(os.Stderr, "warning: browser extension disabled:", err)
	} else {
		api.SetExtensionToken(tok)
	}
	srv := &http.Server{Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()

	fmt.Printf("lanjut %s is running at %s\nKeep this window open while downloading. Press Ctrl+C to stop (progress is saved).\n", version, url)
	if !*noOpen {
		openBrowser(url)
	}
	err = srv.Serve(ln)
	fmt.Println("Saving progress…")
	m.Shutdown()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func alreadyRunning(url string) bool {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(url + "/api/ping")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return strings.Contains(string(b), `"lanjut"`)
}

func defaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Join(home, "Downloads")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
