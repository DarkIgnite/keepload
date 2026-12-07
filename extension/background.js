"use strict";

importScripts("common.js");

const MENU_ID = "keepload-download";

chrome.runtime.onInstalled.addListener((details) => {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: MENU_ID,
      title: "Download with Keepload",
      contexts: ["link", "video", "audio"],
    });
  });
  // First install: open the setup page, which connects to Keepload.
  if (details.reason === "install") chrome.runtime.openOptionsPage();
});

chrome.contextMenus.onClicked.addListener((info) => {
  if (info.menuItemId !== MENU_ID) return;
  const url = info.linkUrl || info.srcUrl;
  if (!url) return;
  send(url, info.frameUrl || info.pageUrl).catch((err) => notify("Keepload", err.message));
});

// The toolbar button brings the Keepload window to the front.
chrome.action.onClicked.addListener(async () => {
  const s = await getSettings();
  if (!s.token) return chrome.runtime.openOptionsPage();
  try {
    const res = await fetch(serverBase(s) + "/api/show", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Keepload-Token": s.token },
      body: "{}",
    });
    if (res.status === 403) return chrome.runtime.openOptionsPage();
    if (!res.ok) chrome.tabs.create({ url: serverBase(s) + "/" });
  } catch {
    notify("Keepload", NOT_RUNNING);
  }
});

// Catch browser downloads, IDM style. The browser's copy is paused, not
// cancelled, while Keepload checks the link: some links work only once (game
// server panels, for example), and the browser has already used it. If
// Keepload cannot take the download, the browser's copy simply continues.
// Downloads this extension started itself (the last-resort fallback) are
// left alone.
chrome.downloads.onCreated.addListener(async (item) => {
  const s = await getSettings();
  if (!s.intercept || !s.token) return;
  if (item.byExtensionId === chrome.runtime.id) return;
  if (item.state !== "in_progress") return;
  const url = item.finalUrl || item.url;
  if (!/^https?:/i.test(url)) return; // blob:, data:, file: stay in the browser
  const size = item.totalBytes > 0 ? item.totalBytes : item.fileSize;
  if (size > 0) {
    if (size < Number(s.minSizeMB) * 1024 * 1024) return;
  } else if (!s.catchUnknown) {
    return;
  }

  let paused = false;
  try {
    await chrome.downloads.pause(item.id);
    paused = true;
  } catch { /* not pausable: it keeps going while we ask */ }

  try {
    await send(url, item.referrer, s);
  } catch (err) {
    if (await keepInBrowser(item.id, paused)) {
      notify("The browser keeps this download", err.message + "\nKeepload could not take it, so it continues in the browser.");
    } else {
      notify("Keepload could not take this download", err.message + "\nThe browser will try again.");
      chrome.downloads.download({ url: item.url });
    }
    return;
  }
  try {
    await chrome.downloads.cancel(item.id);
    await chrome.downloads.erase({ id: item.id });
  } catch { /* already finished or gone */ }
});

// keepInBrowser lets the browser's own copy carry on. It reports false if
// that copy is gone.
async function keepInBrowser(id, paused) {
  try {
    const [d] = await chrome.downloads.search({ id });
    if (!d) return false;
    if (d.state === "complete") return true;
    if (d.state !== "in_progress") return false;
    if (paused || d.paused) await chrome.downloads.resume(id);
    return true;
  } catch {
    return false;
  }
}

// send hands url to Keepload with the cookies, Referer and User-Agent the
// browser would use, so downloads that need a login work there too.
async function send(url, pageUrl, s) {
  s = s || (await getSettings());
  if (!s.token) {
    chrome.runtime.openOptionsPage();
    throw new Error("Connect this browser to Keepload first.");
  }

  const headers = { "User-Agent": navigator.userAgent };
  const referer = refererFor(url, pageUrl);
  if (referer) headers.Referer = referer;
  const cookie = await cookieHeader(url);
  if (cookie) headers.Cookie = cookie;

  const body = { url, headers };
  if (s.dir) body.dir = s.dir;
  if (Number(s.connections) > 0) body.connections = Number(s.connections);

  let res;
  try {
    res = await fetch(serverBase(s) + "/api/downloads", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Keepload-Token": s.token },
      body: JSON.stringify(body),
    });
  } catch {
    throw new Error(NOT_RUNNING);
  }
  const data = await res.json().catch(() => ({}));
  if (res.status === 403) {
    await chrome.storage.local.set({ token: "" });
    chrome.runtime.openOptionsPage();
    throw new Error("Keepload no longer trusts this browser. Click Connect to pair again.");
  }
  if (!res.ok) throw new Error(data.error || res.statusText);

  const name = (data.path || "").split(/[\\/]/).pop() || url;
  notify("Downloading with Keepload", name);
  return data;
}

// cookieHeader builds the Cookie header the browser would send for url,
// HttpOnly cookies included. Longer paths go first, as browsers do.
async function cookieHeader(url) {
  const cookies = await chrome.cookies.getAll({ url });
  cookies.sort((a, b) => b.path.length - a.path.length);
  return cookies.map((c) => `${c.name}=${c.value}`).join("; ");
}

// refererFor follows the browser's default policy
// (strict-origin-when-cross-origin): the full page address for the same
// origin, only the origin for other sites, nothing from https to http.
function refererFor(url, pageUrl) {
  if (!pageUrl) return "";
  try {
    const target = new URL(url);
    const page = new URL(pageUrl);
    if (!/^https?:$/.test(page.protocol)) return "";
    if (page.protocol === "https:" && target.protocol === "http:") return "";
    if (page.origin === target.origin) return page.href.split("#")[0];
    return page.origin + "/";
  } catch {
    return "";
  }
}

function notify(title, message) {
  chrome.notifications.create({
    type: "basic",
    iconUrl: "icons/icon128.png",
    title,
    message: String(message).slice(0, 300),
  });
}
