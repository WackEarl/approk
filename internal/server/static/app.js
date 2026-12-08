"use strict";
if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}
document.addEventListener("click", (e) => {
  const el = e.target.closest("[data-confirm]");
  if (el && !window.confirm(el.dataset.confirm)) {
    e.preventDefault();
  }
});

// Live log: the stream sends the whole log from the start, then new lines.
const live = document.getElementById("live-log");
if (live && window.EventSource) {
  const es = new EventSource(live.dataset.stream);
  let fresh = true;
  es.addEventListener("log", (e) => {
    if (fresh) { live.textContent = ""; fresh = false; }
    const atEnd = live.scrollTop + live.clientHeight >= live.scrollHeight - 4;
    live.textContent += e.data + "\n";
    if (atEnd) live.scrollTop = live.scrollHeight;
  });
  es.addEventListener("state", (e) => {
    const st = document.getElementById("run-state");
    if (st) { st.textContent = e.data; st.className = "state " + e.data; }
  });
  es.addEventListener("end", () => { es.close(); window.location.reload(); });
}

// Narrow screens: the header menu button shows and hides navigation and theme switch.
(() => {
  const toggle = document.getElementById("menu-toggle");
  const menu = document.getElementById("site-menu");
  if (!toggle || !menu) return;
  const narrow = window.matchMedia("(max-width: 40rem)");

  function setOpen(open) {
    toggle.setAttribute("aria-expanded", String(open));
    menu.classList.toggle("is-open", open);
  }

  toggle.addEventListener("click", () => {
    setOpen(toggle.getAttribute("aria-expanded") !== "true");
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && toggle.getAttribute("aria-expanded") === "true" && narrow.matches) {
      setOpen(false);
      toggle.focus();
    }
  });

  // Close when a click lands outside the header.
  document.addEventListener("click", (e) => {
    if (toggle.getAttribute("aria-expanded") === "true" && !e.target.closest(".topbar")) {
      setOpen(false);
    }
  });

  narrow.addEventListener("change", () => setOpen(false));
})();

// Live status next to fixed actions: every probe is asked on its own, so a slow
// target does not hold back the others. The server caches the answers; "Check
// again" asks for a newer one but never causes a probe within 5 s of the last.
(() => {
  const marks = document.querySelectorAll("[data-probe]");
  if (!marks.length || !window.fetch) return;
  const text = { ok: "ok", failed: "not ok", unknown: "unknown", pending: "checking…" };
  const keys = [...new Set([...marks].map((el) => el.dataset.probe))];

  function show(key, r) {
    const state = r.state in text ? r.state : "unknown";
    document.querySelectorAll("[data-probe]").forEach((el) => {
      if (el.dataset.probe !== key) return;
      el.dataset.state = state;
      const st = el.querySelector(".probe-state");
      if (st) st.className = "probe-state " + state;
      const tx = el.querySelector(".probe-text");
      if (tx) tx.textContent = text[state];
      const row = el.closest("[data-probe-row]");
      if (!row) return;
      const detail = row.querySelector(".probe-detail");
      if (detail) detail.textContent = r.detail || "";
      const when = row.querySelector(".probe-time");
      if (when) {
        const t = r.checked_at ? new Date(r.checked_at) : null;
        when.textContent = t && !isNaN(t) ? "Checked " + t.toLocaleTimeString() : "";
      }
    });
  }

  async function load(key, refresh) {
    try {
      const resp = await fetch("/probes/" + key.split("/").map(encodeURIComponent).join("/") + (refresh ? "?refresh=1" : ""), {
        credentials: "same-origin",
        headers: { Accept: "application/json" },
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status);
      show(key, await resp.json());
    } catch (err) {
      show(key, { state: "unknown", detail: "The status could not be loaded (" + err.message + ")." });
    }
  }

  const loadAll = (refresh) => Promise.all(keys.map((k) => load(k, refresh)));
  loadAll(false);
  setInterval(() => { if (!document.hidden) loadAll(false); }, 30000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) loadAll(false); });

  const again = document.querySelector(".probe-refresh");
  if (again) {
    again.hidden = false;
    again.addEventListener("click", async () => {
      again.disabled = true;
      await loadAll(true);
      again.disabled = false;
    });
  }
})();
