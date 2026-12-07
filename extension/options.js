"use strict";

const $ = (id) => document.getElementById(id);
const fields = ["intercept", "minSizeMB", "catchUnknown", "dir", "connections", "server", "token"];

function read() {
  return {
    intercept: $("intercept").checked,
    minSizeMB: Math.max(0, Number($("minSizeMB").value) || 0),
    catchUnknown: $("catchUnknown").checked,
    dir: $("dir").value.trim(),
    connections: Number($("connections").value) || 0,
    server: $("server").value.trim() || DEFAULTS.server,
    token: $("token").value.trim(),
  };
}

function show(state, text, help, cls) {
  $("state").textContent = text;
  $("state").className = cls || "";
  $("help").textContent = help || "";
  $("connect").hidden = state === "ok";
}

async function check() {
  switch (await ping()) {
    case "ok":
      return show("ok", "✓ Connected to Keepload", "Downloads you start in this browser go to Keepload.", "ok");
    case "unpaired":
      return show("unpaired", "Not connected yet", "Click Connect, then click Allow in the Keepload window.");
    default:
      return show("offline", "Keepload is not running", "Open the Keepload app, then click Connect.", "bad");
  }
}

async function connect() {
  const btn = $("connect");
  btn.disabled = true;
  try {
    await pair(() => show("waiting", "Waiting for you in Keepload…", "Switch to the Keepload window and click Allow."));
    const s = await getSettings();
    $("token").value = s.token;
    await check();
  } catch (err) {
    show("error", err.message, "", "bad");
  }
  btn.disabled = false;
}

// Settings save as soon as they change.
async function save() {
  await chrome.storage.local.set(read());
  $("saved").textContent = "Saved.";
  clearTimeout(save.t);
  save.t = setTimeout(() => { $("saved").textContent = ""; }, 1200);
}

$("connect").addEventListener("click", connect);
for (const id of fields) $(id).addEventListener("change", async () => {
  await save();
  if (id === "token" || id === "server") check();
});

(async () => {
  const s = await getSettings();
  $("intercept").checked = s.intercept;
  $("minSizeMB").value = s.minSizeMB;
  $("catchUnknown").checked = s.catchUnknown;
  $("dir").value = s.dir;
  $("connections").value = String(s.connections || 0);
  $("server").value = s.server;
  $("token").value = s.token;
  await check();
  // Fresh install: start connecting right away if Keepload is open.
  if (!s.token && $("state").textContent === "Not connected yet") connect();
})();
