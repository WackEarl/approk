// Browser checks of the web UI in a real browser: the sun/moon theme toggle
// and the users table on the admin page (desktop and 390 px). Called by
// TestThemeToggleBrowser and TestUsersTableMobile:
//   node ui.mjs <base url> <theme|users>
// Needs APPROK_UI_USER and APPROK_UI_PASSWORD: an admin to sign in as.
// Exit code 1 when a check fails. Screenshots go to APPROK_UI_SHOTS when set.
import { chromium } from "playwright";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { newContext } from "./signin.mjs";

const [base, suite] = process.argv.slice(2);
if (!base || !["theme", "users"].includes(suite)) {
  console.error("usage: node ui.mjs <base url> <theme|users>");
  process.exit(2);
}
if (!process.env.APPROK_UI_USER) {
  console.error("APPROK_UI_USER and APPROK_UI_PASSWORD are required: the pages are behind the sign-in");
  process.exit(2);
}
const shots = process.env.APPROK_UI_SHOTS || "";
if (shots) mkdirSync(shots, { recursive: true });

let failed = 0;
function check(ok, what) {
  console.log(`${ok ? "ok  " : "FAIL"} ${what}`);
  if (!ok) failed++;
}
async function shot(page, name) {
  if (shots) await page.screenshot({ path: join(shots, name + ".png"), fullPage: true });
}

const browser = await chromium.launch({ channel: process.env.APPROK_AXE_CHANNEL || undefined });

// click fails the check instead of throwing when the element is missing.
async function click(page, selector, tag) {
  try {
    await page.click(selector, { timeout: 3000 });
    return true;
  } catch (e) {
    check(false, `${tag} cannot click ${selector}`);
    return false;
  }
}

// State of the theme: the stored value, data-theme on <html>, the page
// background and the toggle's label and visible icon.
async function themeState(page) {
  return page.evaluate(() => {
    const b = document.getElementById("theme-toggle");
    const shown = (sel) => {
      const el = b && b.querySelector(sel);
      return !!el && getComputedStyle(el).display !== "none";
    };
    return {
      stored: localStorage.getItem("approk-theme"),
      dataTheme: document.documentElement.dataset.theme ?? "",
      bg: getComputedStyle(document.body).backgroundColor,
      label: b ? b.getAttribute("aria-label") : null,
      sun: shown(".theme-icon-sun"),
      moon: shown(".theme-icon-moon"),
      select: !!document.getElementById("theme-select"),
      visible: !!b && b.getBoundingClientRect().width > 0,
    };
  });
}

async function themeSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const tag = `[${scheme} system, ${width}px]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(base + "/admin", { waitUntil: "load" });

    let s = await themeState(page);
    check(!s.select, `${tag} no theme dropdown`);
    check(s.visible, `${tag} theme toggle visible without opening the menu`);
    check(s.stored === null && s.dataTheme === "", `${tag} first visit follows the browser (stored ${s.stored}, data-theme "${s.dataTheme}")`);
    const firstBg = s.bg;
    if (scheme === "light") {
      check(s.moon && !s.sun && s.label === "Switch to dark theme", `${tag} light: moon shown, label "${s.label}"`);
    } else {
      check(s.sun && !s.moon && s.label === "Switch to light theme", `${tag} dark: sun shown, label "${s.label}"`);
    }
    await shot(page, `theme-${scheme}-${width}-before`);

    // Click with the mouse.
    await click(page, "#theme-toggle", tag);
    s = await themeState(page);
    const other = scheme === "light" ? "dark" : "light";
    check(s.stored === other && s.dataTheme === other, `${tag} click switches to ${other} (stored ${s.stored}, data-theme "${s.dataTheme}")`);
    check(s.bg !== firstBg, `${tag} click changes the colours (${firstBg} -> ${s.bg})`);
    check(s.label === `Switch to ${scheme} theme`, `${tag} label after click "${s.label}"`);
    await shot(page, `theme-${scheme}-${width}-after`);

    // Keyboard: focus the toggle and press Enter, then Space.
    // Keyboard focus (:focus-visible): Tab from the start of the page until
    // the toggle has focus.
    await page.evaluate(() => {
      document.body.tabIndex = -1;
      document.body.focus();
      document.body.removeAttribute("tabindex");
    });
    for (let i = 0; i < 30; i++) {
      if (await page.evaluate(() => document.activeElement?.id === "theme-toggle")) break;
      await page.keyboard.press("Tab");
    }
    const focus = await page.evaluate(() => {
      const st = getComputedStyle(document.activeElement);
      return { id: document.activeElement.id, outline: st.outlineStyle !== "none" && parseFloat(st.outlineWidth) >= 2 };
    });
    check(focus.id === "theme-toggle" && focus.outline, `${tag} toggle takes keyboard focus with a visible outline`);
    await page.keyboard.press("Enter");
    s = await themeState(page);
    check(s.stored === scheme, `${tag} Enter switches back to ${scheme} (stored ${s.stored})`);
    await page.keyboard.press("Space");
    s = await themeState(page);
    check(s.stored === other, `${tag} Space switches to ${other} (stored ${s.stored})`);

    // Reload keeps the choice.
    await page.reload({ waitUntil: "load" });
    s = await themeState(page);
    check(s.dataTheme === other, `${tag} reload keeps ${other} (data-theme "${s.dataTheme}")`);
    await ctx.close();
  }

  // Migration: "system" stored by earlier versions follows the browser.
  for (const scheme of ["light", "dark"]) {
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width: 1280, height: 800 } });
    await ctx.addInitScript(() => localStorage.setItem("approk-theme", "system"));
    const page = await ctx.newPage();
    await page.goto(base + "/admin", { waitUntil: "load" });
    let s = await themeState(page);
    check(s.dataTheme === "", `[stored system, ${scheme} system] follows the browser (data-theme "${s.dataTheme}")`);
    const want = scheme === "light" ? "dark" : "light";
    check(s.label === `Switch to ${want} theme`, `[stored system, ${scheme} system] label "${s.label}"`);
    await click(page, "#theme-toggle", `[stored system, ${scheme} system]`);
    s = await themeState(page);
    check(s.stored === want && s.dataTheme === want, `[stored system, ${scheme} system] click stores ${want} (stored ${s.stored})`);
    await ctx.close();
  }

  // Another tab changes the stored theme: this tab follows, label included.
  {
    const ctx = await newContext(browser, base, { colorScheme: "light", viewport: { width: 1280, height: 800 } });
    const a = await ctx.newPage();
    const b = await ctx.newPage();
    await a.goto(base + "/admin", { waitUntil: "load" });
    await b.goto(base + "/admin", { waitUntil: "load" });
    await click(b, "#theme-toggle", "[two tabs]");
    await a.waitForFunction(() => document.documentElement.dataset.theme === "dark", null, { timeout: 3000 }).catch(() => {});
    const s = await themeState(a);
    check(s.dataTheme === "dark" && s.label === "Switch to light theme" && s.sun, `[two tabs] other tab switches to dark: this tab data-theme "${s.dataTheme}", label "${s.label}"`);
    await ctx.close();
  }
}

async function usersSuite() {
  for (const width of [1280, 390]) {
    const tag = `[${width}px]`;
    const ctx = await newContext(browser, base, { viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(base + "/admin", { waitUntil: "load" });
    const info = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("table.users tr")].slice(1);
      return {
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth,
        rows: rows.map((tr) => {
          const name = tr.cells[0].childNodes[0].textContent.trim();
          const links = [...tr.querySelectorAll("td.row-actions a, td.row-actions button")].map((el) => {
            const r = el.getBoundingClientRect();
            const range = document.createRange();
            range.selectNodeContents(el);
            // The screen-reader-only part ("user alice") is clipped to 1 px.
            const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
            const rects = [];
            for (let n = walker.nextNode(); n; n = walker.nextNode()) {
              if (n.parentElement.closest(".sr-only")) continue;
              const r = document.createRange();
              r.selectNodeContents(n);
              rects.push(...[...r.getClientRects()].filter((x) => x.width > 0));
            }
            const lines = new Set(rects.map((x) => Math.round(x.top))).size;
            return { text: el.textContent.trim(), href: el.getAttribute("href") || "", left: r.left, right: r.right, height: r.height, lines };
          });
          return { name, links };
        }),
      };
    });
    check(info.scrollWidth <= info.innerWidth, `${tag} no horizontal page scroll (${info.scrollWidth} > ${info.innerWidth})`);
    const alice = info.rows.find((r) => r.name === "alice");
    check(!!alice, `${tag} users table lists alice`);
    const del = alice && alice.links.find((l) => l.text.startsWith("Delete"));
    check(!!del, `${tag} alice has a Delete action`);
    for (const row of info.rows) {
      for (const l of row.links) {
        check(l.left >= 0 && l.right <= info.innerWidth, `${tag} ${row.name}: "${l.text}" inside the viewport (${Math.round(l.left)}..${Math.round(l.right)} of ${info.innerWidth})`);
        check(l.lines <= 1, `${tag} ${row.name}: "${l.text}" on one line (${l.lines})`);
        if (width < 500) check(l.height >= 44, `${tag} ${row.name}: "${l.text}" touch target ${Math.round(l.height)}px >= 44px`);
      }
    }
    await shot(page, `users-${width}`);
    if (del) {
      await page.goto(new URL(del.href, base).href, { waitUntil: "load" });
      const c = await page.evaluate(() => {
        const btn = [...document.querySelectorAll("button")].find((b) => b.textContent.trim() === "Delete user");
        const r = btn && btn.getBoundingClientRect();
        return { h1: document.querySelector("h1")?.textContent.trim(), btn: !!btn, right: r ? r.right : 0, csrf: !!document.querySelector('form input[name="csrf"]'), scrollWidth: document.documentElement.scrollWidth, innerWidth };
      });
      check(c.h1 === "Delete user alice?", `${tag} confirmation page heading "${c.h1}"`);
      check(c.btn && c.csrf && c.right <= c.innerWidth && c.scrollWidth <= c.innerWidth, `${tag} confirmation page has the Delete user button and CSRF, fits the width`);
      await shot(page, `users-delete-confirm-${width}`);
    }
    await ctx.close();
  }
}

if (suite === "theme") await themeSuite();
else await usersSuite();
await browser.close();
console.log(failed === 0 ? `${suite}: ok` : `${suite}: ${failed} problem(s)`);
process.exit(failed === 0 ? 0 : 1);
