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
