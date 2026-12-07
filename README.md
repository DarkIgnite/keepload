# lanjut

**Downloads that survive a dropped connection.**

`lanjut` (Indonesian for *"continue"*) is a small download manager for very
large files: server backups, disk images, datasets. When a browser download of
a 100 GB file dies because the Wi-Fi blinked, you usually start again from
zero. lanjut keeps going.

- **Waits out network drops.** Every connection retries on its own with
  backoff, forever by default. When the network comes back, all connections
  pick up within about a second.
- **Survives restarts.** Progress is saved to disk every two seconds. Close the
  app, crash it, or reboot, and the download continues from where it stopped.
- **Fast.** It downloads 8 parts in parallel (up to 32), and connections that
  finish early take over half of the slowest one's remaining range.
- **Fixes expired links.** Signed download links often expire after an hour.
  Paste a fresh link and the download continues, after lanjut checks that it
  is still the same file (size and ETag).
- **Works with logged-in downloads.** Paste a *Copy as cURL* command from your
  browser and lanjut uses the same cookies and headers.
- **Optional SHA-256 check** once the download is complete.
- **Web UI and CLI** in one small binary with no dependencies, for Windows,
  Linux and macOS.

## Install

Download the binary for your system from the
[Releases](../../releases) page. There is nothing to install: run it.

Or build it yourself with Go 1.25 or newer:

```sh
go install github.com/ryanfadhila/lanjut@latest
```

## Use

### Web UI

Run `lanjut` (or double-click `lanjut.exe`). It opens
`http://127.0.0.1:7878` in your browser. Keep the window open while
downloading. Downloads that were running when you closed it continue the next
time you start it.

Paste a link, choose a folder, and press **Download**. If the link stops
working (403 / 404 / expired), press **Update link** on that download and paste
a new one.

### Command line

```sh
lanjut get https://example.com/backup.tar.gz
lanjut get -o D:\Backups\ -c 16 https://example.com/backup.tar.gz
lanjut get -sha256 9f86d08...  https://example.com/disk.img
```

Press **Ctrl+C** to pause. Run the same command again to continue, or use
`lanjut resume <file>.lanjut`.

| Option | Meaning |
| --- | --- |
| `-o path` | file or folder to save to (default: current folder) |
| `-c n` | parallel connections (default 8) |
| `-H "Name: value"` | extra request header, can repeat |
| `-curl file` | read the link and headers from a saved *Copy as cURL* command (`-` = stdin) |
| `-sha256 hex` | verify the finished file |
| `-retries n` | give up after n failed attempts in a row (default: never) |

### Downloads that need a login

Many hosting panels only let you download a backup while you are logged in.
To take that session with you:

1. Start the download in the browser, then cancel it.
2. Open DevTools (F12), go to **Network**, and right-click the download request.
3. Choose **Copy > Copy as cURL** (bash or cmd both work).
4. Paste it into lanjut.

The cookies are saved in the download's `.lanjut` progress file so it can
continue later. Treat that file like a password, and know that it is deleted
when the download completes.

### Browser extension

The `extension/` folder is a Chrome / Edge extension that hands downloads to
lanjut the way IDM does, with your cookies, Referer and User-Agent, so
logged-in downloads (hosting-panel backups) work without the *Copy as cURL*
steps.

1. Open `chrome://extensions` (or `edge://extensions`), turn on
   **Developer mode**, choose **Load unpacked**, and pick the `extension`
   folder.
2. Start lanjut, expand **Browser extension** on its page, and copy the
   pairing code into the extension's options page (it opens on install).
3. Right-click a link and choose **Download with lanjut**. To catch big
   downloads automatically, turn on *Send big browser downloads to lanjut*
   in the options (default threshold 100 MB). The browser keeps smaller
   files, and files whose size it does not know.

The pairing code is stored in your config folder
(`%AppData%\lanjut\extension-token`, `~/.config/lanjut/` or
`~/Library/Application Support/lanjut/`). Delete that file and restart lanjut
to make a new one. Requests from the extension must carry it in the
`X-Lanjut-Token` header; a wrong code is refused, and a web page can neither
read the code nor use it. The extension does not run in private windows.

## How it works

```
             probe: GET Range: bytes=0-0
  link ───────────────────────────────────►  size, ETag, Range support?
                                                │
   ┌────────────────────────────────────────────┘
   ▼
  file.part  (pre-sized; sparse on NTFS so no 100 GB zero-fill)
  ├── segment 0  ██████████░░░░░░   ◄── connection 1  Range: bytes=…
  ├── segment 1  ████████████████   (done: its connection splits the
  ├── segment 2  ███████░░░░░░░░░    largest remaining segment and helps)
  └── …
  file.lanjut   (JSON: link, headers, size, ETag, segment positions)
```

- **Saving progress safely.** Positions are copied, then the data file is
  `fsync`ed, then the state is written atomically (temp file + rename). Saved
  progress never counts a byte that is not on disk, so a crash at any moment
  costs at most a couple of seconds of downloading.
- **Hung connections.** A dropped Wi-Fi often leaves a TCP connection open with
  nothing arriving. A per-connection watchdog closes it after 30 s without data,
  and the connection retries.
- **Changed files.** Every response is checked against the expected range,
  total size and ETag. If the server now has a different file, lanjut stops
  instead of mixing two files into one.
- **Range splitting.** Each write reserves its byte range before writing, so
  splitting a segment can never hand the same bytes to two connections.

Code layout:

| Path | What |
| --- | --- |
| `internal/engine` | probing, segments, retries, state, resume |
| `internal/curlimport` | parses *Copy as cURL* (bash, cmd and `$'…'` quoting) |
| `internal/manager` | download list for the UI, persisted across restarts |
| `internal/server` | local HTTP API and the embedded web UI |
| `extension` | Chrome / Edge extension (Manifest V3) |
| `main.go` | CLI |

## Limits

- **The server has to support HTTP Range requests** to resume. Nearly all file
  hosts, CDNs and S3-style storage do. If a server does not, lanjut warns you,
  and a dropped connection restarts that download from zero. No tool can avoid
  this.
- Only plain `GET` downloads; `POST` form downloads are not supported.
- The web UI only listens on `127.0.0.1`, and it refuses requests from other
  websites (Host and Origin checks), so a page you visit cannot start
  downloads. Only the paired extension gets in, with its pairing code.

## Development

```sh
go test ./...        # includes simulated drops, stalls, outages and restarts
go build .
```

The engine tests run against a fake server that cuts connections at random,
stalls them, goes offline, expires links and swaps the file, and they check
the result byte for byte.

## Bahasa Indonesia

`lanjut` adalah download manager untuk file besar (misalnya backup server
100 GB). Kalau WiFi putus, download tidak gagal: setiap koneksi menunggu dan
mencoba lagi sendiri, lalu lanjut begitu internet kembali. Kalau aplikasi
ditutup atau laptop mati, progres tetap tersimpan dan download lanjut dari
posisi terakhir. Link yang kedaluwarsa bisa diganti tanpa mengulang dari nol,
dan download yang butuh login bisa memakai *Copy as cURL* dari DevTools
browser.

Jalankan `lanjut.exe` untuk membuka tampilan web, atau
`lanjut get <link>` di terminal.

## License

MIT, see [LICENSE](LICENSE).
