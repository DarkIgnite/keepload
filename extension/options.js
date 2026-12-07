"use strict";

const $ = (id) => document.getElementById(id);

function read() {
  return {
    token: $("token").value.trim(),
    server: $("server").value.trim() || DEFAULTS.server,
    intercept: $("intercept").checked,
    minSizeMB: Math.max(1, Number($("minSizeMB").value) || DEFAULTS.minSizeMB),
    dir: $("dir").value.trim(),
    connections: Number($("connections").value) || 0,
  };
}

function status(text, cls) {
  $("status").textContent = text;
  $("status").className = cls || "";
}

async function test() {
  const s = read();
  if (!s.token) return status("Paste the pairing code first.", "bad");
  status("Checking…");
  try {
    // A wrong code is refused by lanjut even for this harmless request.
    const res = await fetch(serverBase(s) + "/api/ping", { headers: { "X-Lanjut-Token": s.token } });
    if (res.status === 403) return status("lanjut refused this pairing code.", "bad");
    const data = await res.json();
    if (data.app !== "lanjut") throw new Error();
    status(`Connected to lanjut ${data.version}.`, "ok");
  } catch {
    status("Could not reach lanjut at " + serverBase(s) + ". Is it running?", "bad");
  }
}

$("save").addEventListener("click", async () => {
  const s = read();
  await chrome.storage.local.set(s);
  $("minSizeMB").value = s.minSizeMB;
  $("saved").textContent = "Saved.";
  setTimeout(() => { $("saved").textContent = ""; }, 1500);
  if (s.token) test();
});
$("test").addEventListener("click", test);

(async () => {
  const s = await getSettings();
  $("token").value = s.token;
  $("server").value = s.server;
  $("intercept").checked = s.intercept;
  $("minSizeMB").value = s.minSizeMB;
  $("dir").value = s.dir;
  $("connections").value = String(s.connections || 0);
})();
