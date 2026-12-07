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

// Catch browser downloads, IDM style: cancel the browser's copy and hand the
// link to Keepload. Downloads this extension started itself (the fallback
// below) are left alone.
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

  try {
    await chrome.downloads.cancel(item.id);
    await chrome.downloads.erase({ id: item.id });
  } catch { /* already finished or gone */ }

  try {
    await send(url, item.referrer, s);
  } catch (err) {
    notify("Keepload could not take this download", err.message + "\nThe browser will download it instead.");
    chrome.downloads.download({ url: item.url });
  }
});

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
