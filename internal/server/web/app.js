"use strict";

const $ = (sel, root = document) => root.querySelector(sel);
const cards = new Map(); // id -> card element
let desktop = false;      // running inside the Keepload app window

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

function fmtBytes(n) {
  if (n < 0 || n == null) return "?";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(n < 10 ? 2 : 1)) + " " + units[i];
}

function fmtTime(s) {
  if (!s || !isFinite(s)) return "";
  s = Math.round(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
  if (h) return `${h}h ${m}m`;
  if (m) return `${m}m ${sec}s`;
  return `${sec}s`;
}

function stat(label, value) {
  const span = document.createElement("span");
  span.append(label + " ");
  const b = document.createElement("b");
  b.textContent = value;
  span.append(b);
  return span;
}

function label(d) {
  if (d.status === "downloading") {
    if (d.phase === "verifying") return ["verifying", "downloading"];
    if (d.phase === "connecting") return ["connecting", "downloading"];
    if (d.last_error && d.speed < 1) return ["retrying", "retrying"];
    return ["downloading", "downloading"];
  }
  return [d.status, d.status];
}

function makeCard(d) {
  const el = $("#card").content.firstElementChild.cloneNode(true);
  el.dataset.id = d.id;

  $(".toggle", el).addEventListener("click", async (e) => {
    const btn = e.currentTarget;
    btn.disabled = true;
    try {
      await api("POST", `/api/downloads/${d.id}/${btn.dataset.action}`);
    } catch (err) { alert(err.message); }
    btn.disabled = false;
    refresh();
  });

  $(".remove", el).addEventListener("click", async () => {
    const cur = el._data;
    let files = false;
    if (cur.status !== "done") {
      if (!confirm(`Remove “${cur.name}” from the list?`)) return;
      files = confirm("Also delete the partial file and its progress?\n\nOK = delete them (cannot be undone)\nCancel = keep them on disk");
    } else if (!confirm(`Remove “${cur.name}” from the list? The downloaded file stays on disk.`)) {
      return;
    }
    try {
      await api("DELETE", `/api/downloads/${d.id}${files ? "?files=1" : ""}`);
    } catch (err) { alert(err.message); }
    refresh();
  });

  $(".reveal", el).addEventListener("click", async () => {
    try {
      await api("POST", `/api/downloads/${d.id}/reveal`);
    } catch (err) { alert(err.message); }
  });

  const relink = $(".relink", el);
  $(".link", el).addEventListener("click", () => {
    relink.hidden = !relink.hidden;
    if (!relink.hidden) $("textarea", relink).focus();
  });
  $(".cancel", relink).addEventListener("click", () => { relink.hidden = true; });
  relink.addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = $("button[type=submit]", relink);
    const msg = $(".msg", relink);
    btn.disabled = true;
    msg.textContent = "";
    try {
      await api("POST", `/api/downloads/${d.id}/link`, { input: $("textarea", relink).value });
      relink.hidden = true;
      $("textarea", relink).value = "";
    } catch (err) { msg.textContent = err.message; }
    btn.disabled = false;
    refresh();
  });
  return el;
}

function updateCard(el, d) {
  el._data = d;
  const [text, cls] = label(d);
  el.className = "card " + d.status;
  $(".name", el).textContent = d.name;
  $(".name", el).title = d.url;
  const pill = $(".pill", el);
  pill.textContent = text;
  pill.className = "pill " + cls;

  // One stripe per byte range, so parallel connections are visible.
  const segs = $(".segs", el);
  const parts = [];
  if (d.size > 0) {
    if (d.status === "done") {
      parts.push([0, 100]);
    } else {
      for (const s of d.segments || []) {
        const w = (s.pos - s.start) / d.size * 100;
        if (w > 0) parts.push([s.start / d.size * 100, w]);
      }
    }
  } else if (d.size === 0 || d.status === "done") {
    parts.push([0, 100]);
  }
  while (segs.children.length < parts.length) segs.append(document.createElement("span"));
  while (segs.children.length > parts.length) segs.lastChild.remove();
  parts.forEach(([left, width], i) => {
    segs.children[i].style.left = left + "%";
    segs.children[i].style.width = Math.max(width, 0.15) + "%";
  });

  const stats = $(".stats", el);
  stats.replaceChildren();
  const pct = d.size > 0 ? (d.downloaded / d.size * 100).toFixed(1) + "%" : "";
  stats.append(stat(pct || "Downloaded", `${fmtBytes(d.downloaded)} / ${d.size >= 0 ? fmtBytes(d.size) : "unknown size"}`));
  if (d.status === "downloading") {
    stats.append(stat("Speed", fmtBytes(d.speed) + "/s"));
    if (d.eta) stats.append(stat("ETA", fmtTime(d.eta)));
    stats.append(stat("Connections", String(d.connections)));
  }
  if (d.retries) stats.append(stat("Retries", String(d.retries)));
  if (!d.resumable && d.status !== "done") stats.append(stat("", "⚠ server cannot resume: a dropped connection restarts from 0"));

  const err = $(".err", el);
  const msg = d.status === "error" ? d.error : (d.status === "downloading" ? d.last_error : "");
  err.textContent = msg || "";
  err.classList.toggle("soft", d.status !== "error");

  $(".path", el).textContent = d.path;

  const toggle = $(".toggle", el);
  const running = d.status === "downloading";
  toggle.hidden = d.status === "done";
  toggle.textContent = running ? "Pause" : (d.status === "error" ? "Retry" : "Resume");
  toggle.dataset.action = running ? "pause" : "resume";
  $(".link", el).hidden = d.status === "done";
  $(".reveal", el).hidden = !desktop;
}

// Pairing requests from the browser extension wait for the user here.
async function refreshPairs() {
  let list = [];
  try { list = await api("GET", "/api/pair"); } catch { /* keep the old view */ }
  const box = $("#pairs");
  const ids = new Set(list.map((p) => p.id));
  for (const el of [...box.children]) if (!ids.has(el.dataset.id)) el.remove();
  for (const p of list) {
    if (box.querySelector(`[data-id="${p.id}"]`)) continue;
    const el = document.createElement("div");
    el.className = "panel pair";
    el.dataset.id = p.id;
    const text = document.createElement("p");
    const who = document.createElement("b");
    who.textContent = p.browser;
    text.append(who, " wants to send its downloads to Keepload. Allow it only if you just clicked Connect in the Keepload extension.");
    const small = document.createElement("small");
    small.textContent = p.origin;
    const row = document.createElement("div");
    row.className = "row";
    for (const [label, action, cls] of [["Allow", "approve", ""], ["Deny", "deny", "ghost"]]) {
      const b = document.createElement("button");
      b.type = "button";
      b.textContent = label;
      if (cls) b.className = cls;
      b.addEventListener("click", async () => {
        try { await api("POST", `/api/pair/${p.id}/${action}`); } catch (err) { alert(err.message); }
        el.remove();
      });
      row.append(b);
    }
    el.append(text, small, row);
    box.append(el);
  }
}

async function refresh() {
  let list;
  try {
    list = await api("GET", "/api/downloads");
  } catch {
    document.title = "Keepload (not running)";
    $("#total").textContent = "Keepload is not running";
    return;
  }
  const active = list.filter((d) => d.status === "downloading");
  if (active.length) {
    const speed = active.reduce((a, d) => a + d.speed, 0);
    document.title = `${fmtBytes(speed)}/s · Keepload`;
    $("#total").textContent = `${active.length} downloading · ${fmtBytes(speed)}/s`;
  } else {
    document.title = "Keepload";
    $("#total").textContent = "";
  }
  $("#pauseAll").hidden = !active.length;
  $("#resumeAll").hidden = !list.some((d) => d.status === "paused");
  const section = $("#list");
  const seen = new Set();
  list.forEach((d, i) => {
    seen.add(d.id);
    let el = cards.get(d.id);
    if (!el) {
      el = makeCard(d);
      cards.set(d.id, el);
    }
    updateCard(el, d);
    if (section.children[i] !== el) section.insertBefore(el, section.children[i] || null);
  });
  for (const [id, el] of cards) {
    if (!seen.has(id)) { el.remove(); cards.delete(id); }
  }
  $("#empty").hidden = list.length > 0;
}

function toggleAdd(show) {
  const form = $("#add");
  form.hidden = show === undefined ? !form.hidden : !show;
  $("#showAdd").textContent = form.hidden ? "+ Add link" : "Close";
  if (!form.hidden) $("#input").focus();
}
$("#showAdd").addEventListener("click", () => toggleAdd());
for (const [id, path] of [["#pauseAll", "/api/pause-all"], ["#resumeAll", "/api/resume-all"]]) {
  $(id).addEventListener("click", async (e) => {
    e.currentTarget.disabled = true;
    try { await api("POST", path); } catch (err) { alert(err.message); }
    e.currentTarget.disabled = false;
    refresh();
  });
}

$("#add").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#addBtn");
  const msg = $("#addMsg");
  btn.disabled = true;
  btn.textContent = "Checking link…";
  msg.textContent = "";
  try {
    await api("POST", "/api/downloads", {
      input: $("#input").value,
      dir: $("#dir").value,
      connections: Number($("#conns").value),
      sha256: $("#sha").value,
    });
    $("#input").value = "";
    $("#sha").value = "";
    toggleAdd(false);
    localStorage.setItem("keepload.dir", $("#dir").value);
    localStorage.setItem("keepload.conns", $("#conns").value);
  } catch (err) {
    msg.textContent = err.message;
  }
  btn.disabled = false;
  btn.textContent = "Download";
  refresh();
});

$("#ext").addEventListener("toggle", async (e) => {
  if (!e.currentTarget.open || $("#token").value) return;
  try {
    const t = await api("GET", "/api/extension/token");
    $("#token").value = t.enabled ? t.token : "unavailable";
  } catch (err) {
    $("#token").value = err.message;
  }
});
$("#copyToken").addEventListener("click", async (e) => {
  const btn = e.currentTarget;
  try {
    await navigator.clipboard.writeText($("#token").value);
  } catch {
    $("#token").select();
    document.execCommand("copy");
  }
  btn.textContent = "Copied";
  setTimeout(() => { btn.textContent = "Copy"; }, 1500);
});

(async () => {
  try {
    const s = await api("GET", "/api/settings");
    $("#dir").value = localStorage.getItem("keepload.dir") || s.default_dir;
    $("#ver").textContent = s.version;
    desktop = !!s.desktop;
  } catch { /* the list refresh shows the problem */ }
  const conns = localStorage.getItem("keepload.conns");
  if (conns) $("#conns").value = conns;
  refresh();
  refreshPairs();
  setInterval(refresh, 1000);
  setInterval(refreshPairs, 1000);
})();
