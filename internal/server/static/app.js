"use strict";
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

// A link to a closed <details> (for example #template on the run page, from the
// hint on the approval page) opens it and scrolls to it, also when the hash
// changes on the page. Without JavaScript the link ends at the closed box.
(() => {
  function openTarget() {
    let id = location.hash.slice(1);
    try { id = decodeURIComponent(id); } catch (e) { return; }
    const el = id ? document.getElementById(id) : null;
    if (!el || el.tagName !== "DETAILS" || el.open) return;
    el.open = true;
    el.scrollIntoView();
  }
  openTarget();
  window.addEventListener("hashchange", openTarget);
})();

// Live status next to fixed actions: one request per executor alias answers all
// of its probes, so a page with six probes does not send six requests. The
// server caches the answers; "Check again" asks for a newer one but never causes
// a probe within 5 s of the last.
(() => {
  const marks = document.querySelectorAll("[data-probe]");
  if (!marks.length || !window.fetch) return;
  const text = { ok: "ok", failed: "not ok", unknown: "unknown", pending: "checking…" };
  const keys = [...new Set([...marks].map((el) => el.dataset.probe))];
  const aliases = [...new Set(keys.map((k) => k.split("/")[0]))];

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

  async function load(alias, refresh) {
    const mine = keys.filter((k) => k.split("/")[0] === alias);
    try {
      const resp = await fetch("/probes/" + encodeURIComponent(alias) + (refresh ? "?refresh=1" : ""), {
        credentials: "same-origin",
        headers: { Accept: "application/json" },
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status);
      const answer = await resp.json();
      const byKey = new Map((answer.probes || []).map((r) => [r.key, r]));
      for (const key of mine) {
        show(key, byKey.get(key) || { state: "unknown", detail: "The status could not be loaded (not in the answer)." });
      }
    } catch (err) {
      for (const key of mine) {
        show(key, { state: "unknown", detail: "The status could not be loaded (" + err.message + ")." });
      }
    }
  }

  const loadAll = (refresh) => Promise.all(aliases.map((a) => load(a, refresh)));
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
