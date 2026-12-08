// Applies the saved colour theme before the first paint. Loaded without
// defer in <head>, so it must not touch the body.
"use strict";
(() => {
  // Marks that JavaScript runs, before the first paint: on narrow screens the
  // header then shows the menu button instead of the wrapped navigation.
  document.documentElement.classList.add("js");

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

  // theme-color follows the system via its media attribute. A manual choice
  // overrides that: "all" always matches, "not all" never does.
  const themeColor = {
    light: document.querySelector('meta[name="theme-color"][media*="light"]'),
    dark: document.querySelector('meta[name="theme-color"][media*="dark"]'),
  };

  function apply(theme) {
    if (theme === "system") {
      delete document.documentElement.dataset.theme;
    } else {
      document.documentElement.dataset.theme = theme;
    }
    if (themeColor.light && themeColor.dark) {
      themeColor.light.media = theme === "dark" ? "not all" : theme === "light" ? "all" : "(prefers-color-scheme: light)";
      themeColor.dark.media = theme === "light" ? "not all" : theme === "dark" ? "all" : "(prefers-color-scheme: dark)";
    }
  }

  function syncSelect(theme) {
    const select = document.getElementById("theme-select");
    if (select) select.value = theme;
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
    if (e.key === KEY || e.key === null) { // null: the other tab cleared storage
      const theme = stored();
      apply(theme);
      syncSelect(theme);
    }
  });
})();
