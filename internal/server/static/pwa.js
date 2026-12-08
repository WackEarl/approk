"use strict";
// Service worker: a new version installs in the background and waits. The
// page then offers "Reload"; only that click activates it and reloads, so an
// update never changes the page under someone who is typing.
if ("serviceWorker" in navigator) {
  let reloadRequested = false;
  const offerUpdate = (worker) => {
    if (document.getElementById("update-banner")) return;
    const bar = document.createElement("div");
    bar.id = "update-banner";
    bar.className = "update-banner";
    bar.setAttribute("role", "status");
    const text = document.createElement("span");
    text.textContent = "A new version of approk is available.";
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "update-reload";
    btn.textContent = "Reload";
    btn.addEventListener("click", () => {
      reloadRequested = true;
      btn.disabled = true;
      worker.postMessage({ type: "SKIP_WAITING" });
    });
    bar.append(text, btn);
    document.body.append(bar);
  };
  navigator.serviceWorker.addEventListener("controllerchange", () => {
    if (reloadRequested) window.location.reload();
  });
  navigator.serviceWorker.register("/sw.js").then((reg) => {
    // Only a page that is already controlled has something to update; the very
    // first install activates by itself and needs no prompt.
    if (reg.waiting && navigator.serviceWorker.controller) offerUpdate(reg.waiting);
    reg.addEventListener("updatefound", () => {
      const worker = reg.installing;
      if (!worker) return;
      worker.addEventListener("statechange", () => {
        if (worker.state === "installed" && navigator.serviceWorker.controller) offerUpdate(worker);
      });
    });
    const check = () => reg.update().catch(() => {});
    document.addEventListener("visibilitychange", () => { if (!document.hidden) check(); });
    setInterval(check, 60 * 60 * 1000);
  }).catch(() => {});
}
