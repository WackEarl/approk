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

// Wide screens: "System" and the user name open their group of the navigation,
// at most one at a time. Escape closes it and returns the focus to its button, a
// click beside it closes it. On narrow screens the buttons are hidden and the
// groups are always open (see style.css).
(() => {
  const groups = [...document.querySelectorAll(".topbar .dd")];
  if (!groups.length) return;
  const button = (g) => g.querySelector(".dd-btn");
  const isOpen = (g) => button(g).getAttribute("aria-expanded") === "true";

  function setOpen(group) {
    for (const g of groups) {
      button(g).setAttribute("aria-expanded", String(g === group));
      g.classList.toggle("is-open", g === group);
      g.classList.remove("flip");
    }
    // A panel that would leave the window on the right opens to the left.
    if (group && group.querySelector(".dd-panel").getBoundingClientRect().right > document.documentElement.clientWidth) {
      group.classList.add("flip");
    }
  }

  for (const g of groups) {
    button(g).addEventListener("click", () => setOpen(isOpen(g) ? null : g));
  }

  document.addEventListener("keydown", (e) => {
    const open = e.key === "Escape" && groups.find(isOpen);
    if (!open) return;
    setOpen(null);
    button(open).focus();
  });

  document.addEventListener("click", (e) => {
    const open = groups.find(isOpen);
    if (open && !open.contains(e.target)) setOpen(null);
  });

  window.matchMedia("(max-width: 40rem)").addEventListener("change", () => setOpen(null));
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

// "Also show formatted code": the formatted versions are in the page, so the
// checkbox shows them without a reload and nothing that was entered is lost. The
// server only remembers the choice for the next page. Without JavaScript the
// button Apply sends the form.
(() => {
  const form = document.getElementById("code-view");
  if (!form) return;
  const box = form.elements.formatted;
  form.querySelector("button").hidden = true;
  function show() {
    for (const el of document.querySelectorAll(".formatted")) el.hidden = !box.checked;
  }
  let saved = Promise.resolve(); // one after the other: the last choice counts
  box.addEventListener("change", () => {
    show();
    const body = new URLSearchParams(new FormData(form));
    saved = saved.then(() => fetch("/formatted", { method: "POST", body, redirect: "manual", keepalive: true })).catch(() => {});
  });
  form.addEventListener("submit", (e) => e.preventDefault()); // Enter on the checkbox
  // The browser can restore the checkbox of an earlier visit.
  show();
  window.addEventListener("pageshow", show);
})();

// Answers that can be taken back: count down, and hide a row that is over (its
// place stays, see style.css). The server says how much time was left when it
// made the page, so its clock does not matter. Without JavaScript the row stays,
// and a late click is answered with "Too late".
(() => {
  const rows = [...document.querySelectorAll("[data-undo-ms]")];
  if (!rows.length) return;
  const nav = performance.getEntriesByType("navigation")[0];
  const made = Date.now() - performance.now() + (nav ? nav.responseStart : 0);

  function tick() {
    for (const row of rows) {
      const left = Math.ceil((made + Number(row.dataset.undoMs) - Date.now()) / 1000);
      if (left > 0) {
        const el = row.querySelector(".undo-left");
        if (el.textContent !== String(left)) el.textContent = String(left);
        continue;
      }
      // The keyboard goes on from the content, not from the start of the page.
      if (row.contains(document.activeElement)) document.getElementById("main").focus({ preventScroll: true });
      row.classList.add("is-over");
    }
    if (rows.every((row) => row.classList.contains("is-over"))) clearInterval(timer);
  }
  const timer = setInterval(tick, 250);
  tick();
  document.addEventListener("visibilitychange", tick);
  window.addEventListener("pageshow", tick);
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

// Images of a document (#586): a tap on a picture opens it in a full-screen dialog with its alt text, a counter and Previous/Next over
// all pictures of the document (it wraps, so two pictures toggle), "Actual size" (the dialog scrolls both ways, the page may be
// pinched) and Close (Esc too; the focus goes back to the picture). The arrow keys step through the pictures, unless the picture
// is at actual size, where they scroll. Without JavaScript the link opens the file itself. No inline script, no CSP change.
(() => {
  if (!window.HTMLDialogElement || !document.querySelector("a.doc-img")) return;
  let dlg = null;
  let links = [];
  let at = 0;
  const part = {};

  function button(cls, text) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = cls;
    b.textContent = text;
    return b;
  }

  function build() {
    dlg = document.createElement("dialog");
    dlg.className = "lightbox";
    dlg.setAttribute("aria-label", "Image viewer");
    const bar = document.createElement("div");
    bar.className = "lb-bar";
    part.count = document.createElement("span");
    part.count.className = "lb-count";
    part.count.setAttribute("aria-live", "polite");
    part.actual = button("lb-actual", "Actual size");
    part.actual.setAttribute("aria-pressed", "false");
    part.close = button("lb-close", "Close");
    bar.append(part.count, part.actual, part.close);
    part.stage = document.createElement("div");
    part.stage.className = "lb-stage";
    part.stage.tabIndex = 0;
    part.stage.setAttribute("role", "region");
    part.stage.setAttribute("aria-label", "Image");
    part.img = document.createElement("img");
    part.img.alt = "";
    part.stage.append(part.img);
    const foot = document.createElement("div");
    foot.className = "lb-foot";
    part.cap = document.createElement("p");
    part.cap.className = "lb-cap";
    part.cap.setAttribute("aria-hidden", "true"); // the picture's alt text says the same
    part.nav = document.createElement("div");
    part.nav.className = "lb-nav";
    part.prev = button("lb-prev", "Previous");
    part.next = button("lb-next", "Next");
    part.nav.append(part.prev, part.next);
    foot.append(part.cap, part.nav);
    dlg.append(bar, part.stage, foot);
    document.body.append(dlg);

    part.close.addEventListener("click", () => dlg.close());
    part.prev.addEventListener("click", () => show(at - 1));
    part.next.addEventListener("click", () => show(at + 1));
    part.actual.addEventListener("click", () => setActual(!part.stage.classList.contains("actual")));
    dlg.addEventListener("keydown", (e) => {
      if (links.length < 2 || part.stage.classList.contains("actual") || e.altKey || e.ctrlKey || e.metaKey) return;
      if (e.key === "ArrowLeft") { e.preventDefault(); show(at - 1); }
      if (e.key === "ArrowRight") { e.preventDefault(); show(at + 1); }
    });
    dlg.addEventListener("close", () => {
      document.documentElement.classList.remove("lb-open");
      setActual(false);
      const back = links[at];
      if (back && back.isConnected) back.focus();
    });
  }

  function setActual(on) {
    part.stage.classList.toggle("actual", on);
    part.actual.setAttribute("aria-pressed", String(on));
  }

  function show(i) {
    at = (i + links.length) % links.length;
    const a = links[at];
    const pic = a.querySelector("img");
    const alt = pic ? pic.getAttribute("alt") || "" : "";
    part.img.src = a.getAttribute("href");
    part.img.alt = alt;
    part.cap.textContent = alt;
    part.count.textContent = links.length > 1 ? (at + 1) + " / " + links.length : "";
    part.nav.hidden = links.length < 2;
    part.stage.scrollTo(0, 0);
  }

  document.addEventListener("click", (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest("a.doc-img");
    if (!a) return;
    e.preventDefault();
    if (!dlg) build();
    const scope = a.closest(".doc") || document;
    links = [...scope.querySelectorAll("a.doc-img")];
    setActual(false);
    show(Math.max(0, links.indexOf(a)));
    document.documentElement.classList.add("lb-open");
    dlg.showModal();
    part.close.focus();
  });
})();

// The reason on the run page: "Show more" is only there while something is cut. The page already leaves it out for a short
// text; a longer one can still fit into four lines on a wide screen.
(() => {
  const more = document.querySelector("details.reason-more");
  const text = document.querySelector(".reason.fold .reason-text");
  if (!more || !text) return;
  const check = () => { if (!more.open) more.hidden = text.scrollHeight <= text.clientHeight + 1; };
  check();
  window.addEventListener("resize", check);
  if (document.fonts) document.fonts.ready.then(check);
})();
