<p align="center"><img src="docs/icon.png" width="96" alt=""></p>

<h1 align="center">Keepload</h1>

<p align="center"><b>A download manager for Windows that doesn't give up when your Wi-Fi does.</b></p>

You're downloading a 100 GB server backup in the browser. The Wi-Fi drops for
ten seconds, and the browser throws the download away. Keepload doesn't: it
waits for the connection to come back and continues from the exact byte where
it stopped, even after a crash or a reboot.

## What you get

- **Downloads from your browser show up in Keepload automatically**, just like
  a torrent client. A small extension for Chrome and Edge hands them over, with
  your login cookies, so downloads behind a login work too.
- **Pause, resume and remove**, one by one or all at once.
- **Survives network drops.** Each connection waits and retries by itself. When
  the internet comes back, everything resumes within about a second.
- **Survives restarts.** Close the app, crash it, or reboot: Keepload picks up
  where it stopped.
- **Fast.** Up to 32 connections per file, and connections that finish early
  take over part of the slowest one's work.
- **Expired links can be fixed.** If a temporary download link expires
  halfway, paste a new one with **Update link**. Keepload checks it is the same
  file and keeps the progress.
- **Lives in the tray.** Closing the window keeps downloads running. It can
  start with Windows.

## Install

### 1. The app

1. Download `keepload-…-windows-amd64.exe` from the
   [latest release](../../releases/latest) and save it as `Keepload.exe`
   wherever you like.
2. Double-click it. The Keepload window opens and an icon appears in the tray
   (next to the clock).

> Windows may show “Windows protected your PC” the first time, because the app
> is not code-signed. Click **More info › Run anyway**.

### 2. The browser extension (Chrome or Edge)

1. Download `keepload-extension-….zip` from the same release and unzip it.
2. Open `chrome://extensions` (or `edge://extensions`), turn on
   **Developer mode**, click **Load unpacked**, and pick the unzipped folder.
3. The Keepload setup page opens. With the app running, click **Connect**,
   then click **Allow** in the Keepload window.

That's it. From now on, downloads you start in the browser go to Keepload.
Right-click any link and choose **Download with Keepload** to send it yourself.

In the extension's settings you can choose the minimum file size to catch
(1 MB by default), whether to also catch downloads whose size isn't known yet
(common for server backups), the save folder, and the number of connections.

## Using it

| To | Do this |
| --- | --- |
| Pause or continue a download | **Pause** / **Resume** on the download, or **Pause all** / **Resume all** at the top |
| Fix a download whose link expired | **Update link**, then paste a fresh link or a *Copy as cURL* command |
| Find the file | **Show in folder** |
| Add a link by hand | **+ Add link** |
| Close the window but keep downloading | Close it. Keepload stays in the tray |
| Quit completely | Right-click the tray icon › **Quit Keepload** (progress is saved) |
| Start Keepload with Windows | Right-click the tray icon › **Start with Windows** |

### Without the extension: Copy as cURL

For a download that needs a login: open DevTools (F12) › **Network**,
right-click the download request › **Copy › Copy as cURL**, and paste it into
**+ Add link**. Keepload uses the same cookies.

### Command line

`keepload-cli` does the same from a terminal (on Linux and macOS this is the
normal `keepload` binary):

```sh
keepload-cli get https://example.com/backup.tar.gz
keepload-cli get -o D:\Backups\ -c 16 -sha256 9f86d08… https://example.com/disk.img
keepload-cli resume D:\Backups\disk.img.keepload
```

Press Ctrl+C to pause and run the same command again to continue. Run
`keepload-cli help` for all options.

## How it works

```
browser ──extension──► Keepload app (tray + window)
                         │  local API on 127.0.0.1:7878
                         ▼
             probe: GET  Range: bytes=0-0  → size, ETag, resumable?
                         │
  file.part  (pre-sized; sparse on NTFS, so no 100 GB zero-fill first)
  ├── range 0  ██████████░░░░░░  ◄── connection 1   Range: bytes=…
  ├── range 1  ████████████████  (finished: its connection splits the
  ├── range 2  ███████░░░░░░░░░   largest remaining range and helps)
  └── …
  file.keepload  (JSON: link, headers, size, ETag, range positions)
```

- **Progress is saved safely.** Positions are copied, the data is flushed to
  disk (`fsync`), then the progress file is replaced atomically. Saved progress
  never counts a byte that isn't on disk, so a crash costs at most a couple of
  seconds of downloading.
- **Stalled connections are caught.** A dropped Wi-Fi often leaves a
  connection open with nothing arriving. A watchdog reopens it after 30 seconds
  of silence.
- **Files never get mixed up.** Every response is checked against the expected
  range, size and ETag. If the server now serves a different file, Keepload
  stops instead of stitching two files together.
- **Range splitting is race-free.** Each write reserves its bytes first, so a
  split can never give the same bytes to two connections.
- **Only your own browser can talk to it.** The API listens on `127.0.0.1`
  only, checks `Host` and `Origin` so websites can't start downloads, and the
  extension gets its token only after you click **Allow** in the app.

| Code | What it does |
| --- | --- |
| `internal/engine` | probing, ranges, retries, progress file, resume |
| `internal/manager` | the download list, kept across restarts |
| `internal/server` | local API, extension pairing, and the UI (`web/`) |
| `internal/desktop` | Windows window (WebView2), tray icon, start with Windows |
| `internal/curlimport` | reads *Copy as cURL* commands (bash and cmd styles) |
| `extension/` | the Chrome/Edge extension |

## Limits

- **The server must support resuming (HTTP Range requests).** Almost every file
  host, CDN and cloud storage does. If one doesn't, Keepload says so, and a
  dropped connection restarts that download from zero. No tool can avoid that.
- Only normal (GET) downloads. Downloads started by submitting a form (POST)
  stay in the browser.
- The progress file holds the cookies of downloads that need a login, until the
  download finishes. Treat it like a password.
- The window needs the Microsoft Edge WebView2 runtime, which comes with
  Windows 10 and 11. Without it, Keepload opens in your browser instead.

## Building

Requires Go 1.26 or newer.

```sh
go test ./...                                      # includes simulated drops, stalls, outages and restarts
go build -ldflags "-H=windowsgui" -o keepload.exe .  # the Windows app
go build -o keepload-cli.exe .                       # the same with a console, for the terminal
go run ./tools/genicon                             # redraw the icons
```

The engine tests run against a fake server that cuts connections at random,
stalls them, goes offline, expires links and swaps the file. Every result is
checked byte for byte.

## Bahasa Indonesia

Keepload adalah download manager untuk Windows. Kalau WiFi putus di tengah
download file besar (misalnya backup server 100 GB), download tidak hilang:
Keepload menunggu internet kembali lalu lanjut dari posisi terakhir, bahkan
setelah aplikasi ditutup atau laptop restart.

**Cara pakai singkat:**
1. Jalankan `Keepload.exe`. Jendela Keepload muncul dan ikonnya ada di tray.
2. Pasang extension di Chrome/Edge: buka `chrome://extensions`, nyalakan
   **Developer mode**, klik **Load unpacked**, pilih folder extension.
3. Klik **Connect** di halaman extension, lalu **Allow** di Keepload.
4. Selesai. Download apa pun dari browser otomatis masuk ke Keepload, dan bisa
   di-pause, resume, atau hapus.

## License

MIT, see [LICENSE](LICENSE).
