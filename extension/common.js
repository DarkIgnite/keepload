"use strict";

// Settings shared by the service worker and the options page.
const DEFAULTS = {
  server: "http://127.0.0.1:7878", // where the Keepload app listens
  token: "",                       // given by Keepload when the user allows this browser
  intercept: true,                 // send browser downloads to Keepload
  minSizeMB: 1,                    // ...of at least this size
  catchUnknown: true,              // ...and those whose size the browser does not know
  dir: "",                         // "" = Keepload's default folder
  connections: 0,                  // 0 = Keepload's default
};

async function getSettings() {
  const stored = await chrome.storage.local.get(Object.keys(DEFAULTS));
  return { ...DEFAULTS, ...stored };
}

// serverBase is where to reach Keepload. Cookies are sent there, so only an
// http address on this computer is accepted; anything else falls back to the
// default.
function serverBase(s) {
  try {
    const u = new URL(String(s.server || DEFAULTS.server));
    if (u.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(u.hostname)) return u.origin;
  } catch { /* fall through */ }
  return DEFAULTS.server;
}

function browserName() {
  if (navigator.brave) return "Brave"; // Brave otherwise reports itself as Chrome
  const ua = navigator.userAgent;
  if (/Edg\//.test(ua)) return "Microsoft Edge";
  if (/OPR\//.test(ua)) return "Opera";
  if (/Vivaldi\//.test(ua)) return "Vivaldi";
  return "Google Chrome";
}

const NOT_RUNNING = "Keepload is not running. Open Keepload, then try again.";

// pair asks Keepload to trust this browser. Keepload shows the request in
// its window; once the user clicks Allow, it hands over a token, which is
// stored here. onWait is called while waiting for the user.
async function pair(onWait) {
  const base = serverBase(await getSettings());
  let res;
  try {
    res = await fetch(base + "/api/pair", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ browser: browserName() }),
    });
  } catch {
    throw new Error(NOT_RUNNING);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.statusText);
  if (onWait) onWait();

  const deadline = Date.now() + 170_000;
  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 1000));
    let st;
    try {
      const r = await fetch(`${base}/api/pair/${data.id}`, { cache: "no-store" });
      st = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(st.error || r.statusText);
    } catch (err) {
      throw new Error(err.message === "Failed to fetch" ? NOT_RUNNING : err.message);
    }
    if (st.status === "approved") {
      await chrome.storage.local.set({ token: st.token });
      return st.token;
    }
    if (st.status === "denied") throw new Error("Keepload said no. Click Connect to ask again.");
  }
  throw new Error("Keepload did not answer. Click Connect to try again.");
}

// ping checks the connection. It returns "ok", "unpaired", or "offline".
async function ping() {
  const s = await getSettings();
  if (!s.token) {
    try {
      await fetch(serverBase(s) + "/api/ping");
      return "unpaired";
    } catch {
      return "offline";
    }
  }
  try {
    const res = await fetch(serverBase(s) + "/api/ping", { headers: { "X-Keepload-Token": s.token } });
    if (res.status === 403) return "unpaired";
    const data = await res.json();
    return data.app === "keepload" ? "ok" : "offline";
  } catch {
    return "offline";
  }
}
