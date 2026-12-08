// Applies the saved colour theme before the first paint. Loaded without
// defer in <head>, so it must not touch the body.
"use strict";
(() => {
  const KEY = "approk-theme";
  const THEMES = ["system", "light", "dark"];

  function stored() {
    try {
      const t = localStorage.getItem(KEY);
      return THEMES.includes(t) ? t : "system";
    } catch (e) {
      return "system"; // storage blocked
    }
  }

  function apply(theme) {
    if (theme === "system") {
      delete document.documentElement.dataset.theme;
    } else {
      document.documentElement.dataset.theme = theme;
    }
  }

  apply(stored());

  document.addEventListener("DOMContentLoaded", () => {
    const select = document.getElementById("theme-select");
    if (!select) return;
    select.value = stored();
    select.addEventListener("change", () => {
      const theme = THEMES.includes(select.value) ? select.value : "system";
      try {
        localStorage.setItem(KEY, theme);
      } catch (e) {
        // storage blocked: the choice lasts for this page only
      }
      apply(theme);
    });
  });

  // Keep other open tabs in sync.
  window.addEventListener("storage", (e) => {
    if (e.key === KEY) apply(stored());
  });
})();
