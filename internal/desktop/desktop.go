// Package desktop gives Keepload a native window and a tray icon on Windows.
// Elsewhere the UI opens in the default browser.
package desktop

// Options configures the app shell.
type Options struct {
	URL        string // the local UI address
	ShowWindow bool   // open the window at start (false when started with the computer)
	// Activity reports running downloads and their total speed, for the tray tooltip.
	Activity  func() (running int, bytesPerSec float64)
	PauseAll  func()
	ResumeAll func()
	// Quit saves everything; it is called before the app exits.
	Quit func()
}

// App is the running shell. Show and Reveal may be called from any goroutine.
type App struct {
	opts Options
	impl
}

// New prepares the shell; call Run to start it.
func New(opts Options) *App { return &App{opts: opts} }

// HumanSpeed formats a speed for the tray tooltip.
func HumanSpeed(b float64) string {
	units := []string{"B/s", "KB/s", "MB/s", "GB/s"}
	i := 0
	for b >= 1024 && i < len(units)-1 {
		b /= 1024
		i++
	}
	if i == 0 {
		return formatFloat(b, 0) + " " + units[i]
	}
	return formatFloat(b, 1) + " " + units[i]
}
