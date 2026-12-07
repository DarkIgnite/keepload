//go:build windows

package desktop

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows/registry"
)

//go:embed keepload.ico
var trayIcon []byte

var (
	user32                = syscall.NewLazyDLL("user32.dll")
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procShowWindow        = user32.NewProc("ShowWindow")
	procIsIconic          = user32.NewProc("IsIconic")
	procSetForeground     = user32.NewProc("SetForegroundWindow")
	procGetForeground     = user32.NewProc("GetForegroundWindow")
	procBringWindowToTop  = user32.NewProc("BringWindowToTop")
	procGetWindowThreadID = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput = user32.NewProc("AttachThreadInput")
	procFlashWindowEx     = user32.NewProc("FlashWindowEx")
	procGetCurrentThread  = kernel32.NewProc("GetCurrentThreadId")
)

const (
	swShow    = 5
	swRestore = 9
	runKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue  = "Keepload"
)

type impl struct {
	mu      sync.Mutex
	hwnd    uintptr
	opening bool
}

func formatFloat(f float64, prec int) string { return strconv.FormatFloat(f, 'f', prec, 64) }

// Run shows the tray icon (and the window, unless started in the
// background) and blocks until the user quits. Call it from main.
func (a *App) Run() {
	runtime.LockOSThread()
	systray.Run(a.onReady, func() {})
}

// Stop quits the app, for example on Ctrl+C or shutdown.
func (a *App) Stop() { systray.Quit() }

func (a *App) onReady() {
	systray.SetIcon(trayIcon)
	systray.SetTitle("Keepload")
	systray.SetTooltip("Keepload")
	open := systray.AddMenuItem("Open Keepload", "Show the Keepload window")
	systray.AddSeparator()
	pause := systray.AddMenuItem("Pause all", "")
	resume := systray.AddMenuItem("Resume all", "")
	systray.AddSeparator()
	auto := systray.AddMenuItemCheckbox("Start with Windows", "Run Keepload in the tray when you sign in", autostartEnabled())
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit Keepload", "Stop all downloads (progress is saved) and exit")
	systray.SetOnTapped(a.Show)

	go func() {
		for {
			select {
			case <-open.ClickedCh:
				a.Show()
			case <-pause.ClickedCh:
				if a.opts.PauseAll != nil {
					a.opts.PauseAll()
				}
			case <-resume.ClickedCh:
				if a.opts.ResumeAll != nil {
					a.opts.ResumeAll()
				}
			case <-auto.ClickedCh:
				on := !auto.Checked()
				if err := setAutostart(on); err == nil {
					if on {
						auto.Check()
					} else {
						auto.Uncheck()
					}
				}
			case <-quit.ClickedCh:
				if a.opts.Quit != nil {
					a.opts.Quit()
				}
				systray.Quit()
				return
			}
		}
	}()

	go func() {
		for range time.Tick(2 * time.Second) {
			if a.opts.Activity == nil {
				return
			}
			n, speed := a.opts.Activity()
			tip := "Keepload: no active downloads"
			if n == 1 {
				tip = "Keepload: 1 download, " + HumanSpeed(speed)
			} else if n > 1 {
				tip = fmt.Sprintf("Keepload: %d downloads, %s", n, HumanSpeed(speed))
			}
			systray.SetTooltip(tip)
		}
	}()

	if a.opts.ShowWindow {
		a.Show()
	}
}

// Show opens the window, or brings it to the front if it is open.
func (a *App) Show() {
	a.mu.Lock()
	if a.hwnd != 0 {
		h := a.hwnd
		a.mu.Unlock()
		bringToFront(h)
		return
	}
	if a.opening {
		a.mu.Unlock()
		return
	}
	a.opening = true
	a.mu.Unlock()
	go a.window()
}

// window runs one window on its own OS thread until the user closes it.
// Closing the window does not quit: Keepload stays in the tray.
func (a *App) window() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	data := filepath.Join(os.Getenv("LOCALAPPDATA"), "Keepload", "WebView2")
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		DataPath:  data,
		WindowOptions: webview2.WindowOptions{
			Title: "Keepload", Width: 1040, Height: 760, IconId: 1, Center: true,
		},
	})
	if w == nil {
		// No WebView2 runtime: fall back to the default browser.
		a.mu.Lock()
		a.opening = false
		a.mu.Unlock()
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", a.opts.URL).Start()
		return
	}
	a.mu.Lock()
	a.hwnd = uintptr(w.Window())
	a.opening = false
	a.mu.Unlock()
	w.Navigate(a.opts.URL)
	w.Run()
	a.mu.Lock()
	a.hwnd = 0
	a.mu.Unlock()
	w.Destroy()
}

// bringToFront shows the window above the app the user is in. Windows only
// lets the foreground app hand over focus, so this briefly joins the
// foreground window's input queue; if Windows still refuses, the taskbar
// button flashes instead.
func bringToFront(h uintptr) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if iconic, _, _ := procIsIconic.Call(h); iconic != 0 {
		procShowWindow.Call(h, swRestore)
	} else {
		procShowWindow.Call(h, swShow)
	}
	fg, _, _ := procGetForeground.Call()
	if fg == h {
		return
	}
	cur, _, _ := procGetCurrentThread.Call()
	fgThread, _, _ := procGetWindowThreadID.Call(fg, 0)
	if fgThread != 0 && fgThread != cur {
		procAttachThreadInput.Call(cur, fgThread, 1)
		defer procAttachThreadInput.Call(cur, fgThread, 0)
	}
	procBringWindowToTop.Call(h)
	if ok, _, _ := procSetForeground.Call(h); ok == 0 {
		// FLASHWINFO: cbSize, hwnd, dwFlags (FLASHW_ALL|FLASHW_TIMERNOFG), uCount, dwTimeout
		info := struct {
			size    uint32
			hwnd    uintptr
			flags   uint32
			count   uint32
			timeout uint32
		}{hwnd: h, flags: 0x3 | 0xC, count: 3}
		info.size = uint32(unsafe.Sizeof(info))
		procFlashWindowEx.Call(uintptr(unsafe.Pointer(&info)))
	}
}

// Reveal opens Explorer with the file selected.
func (a *App) Reveal(path string) error {
	if _, err := os.Stat(path); err != nil {
		path = filepath.Dir(path)
		cmd := exec.Command("explorer.exe", path)
		return cmd.Start()
	}
	cmd := exec.Command("explorer.exe")
	// Explorer wants /select,"path" exactly; Go's own quoting would break it.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + path + `"`}
	return cmd.Start()
}

func autostartCommand() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return `"` + exe + `" --background`, nil
}

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValue)
	want, _ := autostartCommand()
	return err == nil && v == want
}

func setAutostart(on bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		err := k.DeleteValue(runValue)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	cmd, err := autostartCommand()
	if err != nil {
		return err
	}
	return k.SetStringValue(runValue, cmd)
}
