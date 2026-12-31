// Applies the colour theme before the first paint and runs the theme switch:
// the sun/moon button in the header of the sign-in page, the button on the
// account page otherwise. Loaded without defer in <head>, so it must not touch
// the body.
"use strict";
(() => {
  // Marks that JavaScript runs, before the first paint: on narrow screens the
  // header then shows the menu button instead of the wrapped navigation, and
  // the theme toggle is shown (without JavaScript it would do nothing).
  document.documentElement.classList.add("js");

  const KEY = "approk-theme";
  const darkQuery = window.matchMedia("(prefers-color-scheme: dark)");
  // Set when a click cannot write to storage: the choice for this page.
  let memory = "";

  // The stored choice is "light" or "dark". Anything else, also the "system"
  // of earlier versions, means no choice yet: follow the browser.
  function stored() {
    if (memory) return memory;
    try {
      const t = localStorage.getItem(KEY);
      return t === "light" || t === "dark" ? t : "";
    } catch (e) {
      return ""; // storage blocked
    }
  }

  function systemTheme() {
    return darkQuery.matches ? "dark" : "light";
  }

  // The theme on screen: the stored choice, else the browser's.
  function effective() {
    return stored() || systemTheme();
  }

  // theme-color follows the system via its media attribute. A manual choice
  // overrides that: "all" always matches, "not all" never does.
  const themeColor = {
    light: document.querySelector('meta[name="theme-color"][media*="light"]'),
    dark: document.querySelector('meta[name="theme-color"][media*="dark"]'),
  };

  function apply(theme) {
    if (theme === "light" || theme === "dark") {
      document.documentElement.dataset.theme = theme;
    } else {
      delete document.documentElement.dataset.theme;
    }
    if (themeColor.light && themeColor.dark) {
      themeColor.light.media = theme === "dark" ? "not all" : theme === "light" ? "all" : "(prefers-color-scheme: light)";
      themeColor.dark.media = theme === "light" ? "not all" : theme === "dark" ? "all" : "(prefers-color-scheme: dark)";
    }
  }

  // The toggle shows the theme a click switches to. The icon button shows a
  // moon in the light theme and a sun in the dark theme (the icons follow CSS)
  // and its label tells assistive technology what the click does; the button
  // of the account page says it in its text.
  function syncToggle() {
    const button = document.getElementById("theme-toggle");
    if (!button) return;
    const next = effective() === "dark" ? "light" : "dark";
    if (!button.classList.contains("theme-toggle")) {
      button.textContent = next === "dark" ? "Dark theme" : "Light theme";
      return;
    }
    const label = "Switch to " + next + " theme";
    button.setAttribute("aria-label", label);
    button.setAttribute("title", label);
  }

  apply(stored());

  document.addEventListener("DOMContentLoaded", () => {
    syncToggle();
    const button = document.getElementById("theme-toggle");
    if (!button) return;
    button.addEventListener("click", () => {
      const theme = effective() === "dark" ? "light" : "dark";
      try {
        localStorage.setItem(KEY, theme);
        memory = "";
      } catch (e) {
        // storage blocked: the choice lasts for this page only
        memory = theme;
      }
      apply(theme);
      syncToggle();
    });
  });

  // Without a stored choice the page follows the browser, also when it
  // changes while the page is open.
  darkQuery.addEventListener("change", () => {
    if (!stored()) syncToggle();
  });

  // Keep other open tabs in sync.
  window.addEventListener("storage", (e) => {
    if (e.key === KEY || e.key === null) { // null: the other tab cleared storage
      apply(stored());
      syncToggle();
    }
  });
})();
