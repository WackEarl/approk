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
