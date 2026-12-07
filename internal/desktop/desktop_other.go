//go:build !windows

package desktop

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
)

// Without a native shell the UI opens in the default browser and Run waits
// for Stop.
type impl struct {
	once sync.Once
	stop chan struct{}
}

func formatFloat(f float64, prec int) string { return strconv.FormatFloat(f, 'f', prec, 64) }

func (a *App) init() { a.once.Do(func() { a.stop = make(chan struct{}) }) }

// Run opens the UI unless started in the background, then blocks until Stop.
func (a *App) Run() {
	a.init()
	if a.opts.ShowWindow {
		a.Show()
	}
	<-a.stop
}

// Stop makes Run return.
func (a *App) Stop() {
	a.init()
	select {
	case <-a.stop:
	default:
		close(a.stop)
	}
}

// Show opens the UI in the default browser.
func (a *App) Show() { _ = open(a.opts.URL) }

// Reveal opens the folder that holds path.
func (a *App) Reveal(path string) error { return open(filepath.Dir(path)) }

func open(target string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.Command(name, target).Start()
}
