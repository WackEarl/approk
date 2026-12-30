"use strict";
// Notifications section of the account page: turns Web Push on and off for
// this device. Push needs a service worker, a user gesture for the permission
// prompt, and on iPhone and iPad (iOS 16.4 or later) an app that was added to
// the Home Screen. The notification itself is shown by sw.js; it only opens
// a page and never approves anything.
(() => {
  const root = document.getElementById("push");
  if (!root) return;
  const status = document.getElementById("push-status");
  const hint = document.getElementById("push-hint");
  const enableBtn = document.getElementById("push-enable");
  const disableBtn = document.getElementById("push-disable");
  const testBtn = document.getElementById("push-test");
  const state = document.getElementById("push-state");
  const serverKey = root.dataset.key;
  const csrf = root.dataset.csrf;

  // "On" or "Off" next to "This device".
  const setState = (on) => {
    state.textContent = on ? "On" : "Off";
    state.className = "state " + (on ? "succeeded" : "cancelled");
    state.hidden = false;
  };
  const say = (text, extra) => {
    status.textContent = text;
    status.className = "";
    hint.textContent = extra || "";
    hint.hidden = !extra;
  };
  const show = ({ enable = false, disable = false, test = false }) => {
    enableBtn.hidden = !enable;
    disableBtn.hidden = !disable;
    testBtn.hidden = !test;
  };
  const busy = (on) => { for (const b of [enableBtn, disableBtn, testBtn]) b.disabled = on; };

  const api = async (method, path, body) => {
    const res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    let data = null;
    try { data = await res.json(); } catch (e) { /* not JSON */ }
    if (!res.ok) {
      const err = new Error((data && data.error) || "The server answered " + res.status + ".");
      err.status = res.status;
      throw err;
    }
    return data;
  };

  const keyBytes = (b64url) => {
    const pad = "=".repeat((4 - (b64url.length % 4)) % 4);
    const raw = atob((b64url + pad).replace(/-/g, "+").replace(/_/g, "/"));
    return Uint8Array.from(raw, (c) => c.charCodeAt(0));
  };
  const sameKey = (buf, bytes) => {
    if (!buf) return false;
    const a = new Uint8Array(buf);
    return a.length === bytes.length && a.every((v, i) => v === bytes[i]);
  };

  const ua = navigator.userAgent || "";
  const isIOS = /iPad|iPhone|iPod/.test(ua) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  const standalone = navigator.standalone === true ||
    (typeof window.matchMedia === "function" && window.matchMedia("(display-mode: standalone)").matches);

  if (isIOS && !standalone) {
    say("On iPhone and iPad, notifications only work in the installed app.",
      "Tap Share, then Add to Home Screen, open approk from the Home Screen icon and come back to this page. This needs iOS 16.4 or later.");
    setState(false);
    return;
  }
  if (!("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) {
    say("This browser cannot receive notifications.",
      "Use a current Chrome, Edge, Firefox or Safari, and open approk over https.");
    setState(false);
    return;
  }

  const keyBytesOfServer = keyBytes(serverKey);
  const currentSubscription = async () => {
    const reg = await navigator.serviceWorker.ready;
    return { reg, sub: await reg.pushManager.getSubscription() };
  };

  const markThisDevice = (id) => {
    for (const li of document.querySelectorAll("#push-devices li")) {
      const mark = li.querySelector(".push-this");
      if (mark) mark.hidden = li.dataset.id !== id;
    }
  };

  const refresh = async () => {
    busy(true);
    try {
      let { sub } = await currentSubscription();
      if (sub && !sameKey(sub.options && sub.options.applicationServerKey, keyBytesOfServer)) {
        // The server key changed (a new key file): the old subscription can never receive again.
        await api("POST", "/api/v1/me/push/unsubscribe", { endpoint: sub.endpoint }).catch(() => {});
        await sub.unsubscribe();
        sub = null;
      }
      let registered = false;
      if (sub) {
        const st = await api("POST", "/api/v1/me/push/status", { endpoint: sub.endpoint });
        registered = st.registered;
        markThisDevice(registered ? st.id : "");
        if (!registered) await sub.unsubscribe(); // removed from the list on another device
      } else {
        markThisDevice("");
      }
      setState(registered);
      // The plain cases are said by "On" and "Off": the sentence is for screen readers.
      if (registered) {
        say("Notifications are on for this device.");
        status.className = "sr-only";
        show({ disable: true, test: true });
      } else if (Notification.permission === "denied") {
        say("Notifications are blocked for this site.",
          "Allow them in the browser or system settings for this site, then reload the page.");
        show({});
      } else {
        say("Notifications are off on this device.");
        status.className = "sr-only";
        show({ enable: true });
      }
    } catch (e) {
      state.hidden = true; // unknown: an earlier "On" must not stay
      say("Could not check the notification state: " + e.message);
      show({});
    } finally {
      busy(false);
    }
  };

  enableBtn.addEventListener("click", async () => {
    busy(true);
    try {
      // The permission prompt needs this click, so ask before anything else.
      const permission = await Notification.requestPermission();
      if (permission !== "granted") {
        say("Permission was not granted, so notifications stay off.",
          "You can allow them in the browser or system settings for this site.");
        show(permission === "denied" ? {} : { enable: true });
        return;
      }
      const { reg, sub: old } = await currentSubscription();
      if (old && !sameKey(old.options && old.options.applicationServerKey, keyBytesOfServer)) await old.unsubscribe();
      const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytesOfServer });
      try {
        await api("POST", "/api/v1/me/push/subscriptions", sub.toJSON());
      } catch (e) {
        await sub.unsubscribe(); // keep browser and server in step
        throw e;
      }
      window.location.reload();
    } catch (e) {
      say("Could not turn on notifications: " + e.message);
      show({ enable: true });
    } finally {
      busy(false);
    }
  });

  disableBtn.addEventListener("click", async () => {
    busy(true);
    try {
      const { sub } = await currentSubscription();
      if (sub) {
        await api("POST", "/api/v1/me/push/unsubscribe", { endpoint: sub.endpoint });
        await sub.unsubscribe();
      }
      window.location.reload();
    } catch (e) {
      say("Could not turn off notifications: " + e.message);
    } finally {
      busy(false);
    }
  });

  testBtn.addEventListener("click", async () => {
    busy(true);
    try {
      const { sub } = await currentSubscription();
      await api("POST", "/api/v1/me/push/test", { endpoint: sub ? sub.endpoint : "" });
      say("Test notification sent. It should arrive within a few seconds.");
    } catch (e) {
      say("Could not send the test notification: " + e.message);
    } finally {
      busy(false);
    }
  });

  refresh();
})();
