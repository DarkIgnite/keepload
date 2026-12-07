"use strict";

// Settings shared by the service worker and the options page.
const DEFAULTS = {
  server: "http://127.0.0.1:7878", // where "lanjut ui" listens
  token: "",                       // pairing code shown in lanjut's UI
  intercept: false,                // catch big browser downloads
  minSizeMB: 100,                  // ...at or above this size
  dir: "",                         // "" = lanjut's default folder
  connections: 0,                  // 0 = lanjut's default
};

async function getSettings() {
  const stored = await chrome.storage.local.get(Object.keys(DEFAULTS));
  return { ...DEFAULTS, ...stored };
}

// serverBase is where to reach lanjut. Cookies are sent there, so only an
// http address on this computer is accepted; anything else falls back to the
// default.
function serverBase(s) {
  try {
    const u = new URL(String(s.server || DEFAULTS.server));
    if (u.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(u.hostname)) return u.origin;
  } catch { /* fall through */ }
  return DEFAULTS.server;
}
