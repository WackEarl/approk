// Browser checks of the web UI in a real browser: the pages of a decision (big answer buttons at 390 px), the sun/moon theme toggle,
// the users and clients tables on the admin page (desktop and 390 px) and the structured
// arguments of an approval, the status link in the navigation with the status page,
// and the closed "Save as template…" box of the run page.
// Called by TestThemeToggleBrowser, TestUsersTableMobile,
// TestArgumentsViewBrowser, TestStatusPageBrowser and TestSaveAsTemplateBrowser:
//   node ui.mjs <base url> <theme|users|args|status|template|decision|review-form|review-status|similar-tag|display|multiple|other|undo|code-view> [path]
// Needs APPROK_UI_USER and APPROK_UI_PASSWORD: an admin to sign in as.
// Exit code 1 when a check fails. Screenshots go to APPROK_UI_SHOTS when set.
import { chromium } from "playwright";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import AxeBuilder from "@axe-core/playwright";
import { newContext } from "./signin.mjs";

const [base, suite, suitePath, nestedPath, decidedPath] = process.argv.slice(2);
if (!base || !["theme", "users", "clients", "args", "status", "template", "decision", "next", "inbox", "review-form", "review-status", "similar-tag", "display", "multiple", "other", "undo", "code-view", "nav", "lists"].includes(suite) || ((suite === "args" || suite === "decision") && (!suitePath || !nestedPath || !decidedPath)) || (suite === "next" && (!suitePath || !nestedPath)) || ((suite === "inbox" || suite === "review-form" || suite === "review-status" || suite === "similar-tag" || suite === "display" || suite === "multiple" || suite === "other" || suite === "undo" || suite === "code-view" || suite === "nav") && !suitePath) || (suite === "template" && (!suitePath || !nestedPath)) || (suite === "clients" && !suitePath)) {
  console.error("usage: node ui.mjs <base url> <theme|users|clients|args [approval path]|status|template [approval path] [run path]|decision [open path] [answered path] [expired path]|next [open path] [answered path]|inbox [path]|review-form [approval path]|review-status [approval paths]|similar-tag [approval paths]|display [paths]|multiple [single, open, answered, one more open path]|nav [user name]|other [path without a text field, then three per size: single, single, multiple]|undo [open path, then 13 to answer]|code-view [paths]>");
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
// openNav opens what hides an entry of the navigation: the menu on a narrow
// screen, else the drop-down it is in.
async function openNav(page, selector) {
  const toggle = page.locator("#menu-toggle");
  if (await toggle.isVisible()) {
    if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
    return;
  }
  if (await page.locator(selector).isVisible()) return;
  const panel = await page.evaluate((s) => document.querySelector(s)?.closest(".dd-panel")?.id ?? "", selector);
  if (panel) await page.click(`[aria-controls="${panel}"]`);
}

// The right end of the narrow header: the menu button (signed out: the theme
// button) ends where the content of the header ends, and the inbox badge, if
// there is one, stands directly left of the menu button.
async function headerEnd(page, tag, guest = false) {
  const h = await page.evaluate((selector) => {
    const bar = document.querySelector(".topbar");
    const style = getComputedStyle(bar);
    const r = document.querySelector(selector).getBoundingClientRect();
    return {
      end: bar.getBoundingClientRect().right - parseFloat(style.paddingRight) - parseFloat(style.borderRightWidth),
      left: r.left,
      right: r.right,
      badge: document.querySelector(".topbar .inbox-badge")?.getBoundingClientRect().right ?? null,
      gap: parseFloat(style.columnGap) || 0,
    };
  }, guest ? "#theme-toggle" : "#menu-toggle");
  check(Math.abs(h.right - h.end) <= 1, `${tag} the ${guest ? "theme" : "menu"} button is at the right end of the header (${h.right} vs ${h.end})`);
  if (h.badge !== null) check(Math.abs(h.left - h.badge - h.gap) <= 1, `${tag} the inbox badge is directly left of the menu button (${h.badge} + ${h.gap} vs ${h.left})`);
}

// The compact rows of the lists: no sideways scrolling, 44 px targets, axe
// finds nothing and the keyboard reaches every row and filter; with and
// without JavaScript. Arguments: the paths of the lists, then of an action
// with versions and of an open run.
async function listsSuite() {
  const paths = process.argv.slice(4);
  const targets = ".rows a, .quickf a, input.search, .morefilters > summary, .cancel-row button";
  for (const js of [true, false]) for (const scheme of ["light", "dark"]) for (const width of [1280, 390]) {
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: 844 }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    for (const path of paths) {
      const tag = `[lists ${path}, ${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
      await page.goto(new URL(path, base).href, { waitUntil: "load" });
      const m = await page.evaluate((sel) => {
        const els = [...document.querySelectorAll(sel)];
        return {
          scroll: document.documentElement.scrollWidth,
          client: document.documentElement.clientWidth,
          count: els.length,
          small: els.filter((e) => e.getBoundingClientRect().height < 44).map((e) => `${e.tagName} ${e.textContent.trim().slice(0, 30)} ${e.getBoundingClientRect().height}`),
        };
      }, targets);
      check(m.scroll <= m.client, `${tag} no sideways scrolling (${m.scroll} vs ${m.client})`);
      const list = !path.startsWith("/actions/") && !path.startsWith("/runs/");
      if (list) check(m.count > 0, `${tag} has rows (${m.count})`);
      check(m.small.length === 0, `${tag} rows and filters are at least 44 px high (${m.small.join(", ")})`);
      // axe is a script itself and cannot run in a page without JavaScript; the
      // markup of these pages is the same with it.
      if (js) {
        const results = await new AxeBuilder({ page }).analyze();
        check(results.violations.length === 0, `${tag} axe finds nothing (${results.violations.map((v) => `${v.id}: ${v.nodes[0].target}`).join(", ")})`);
      }
      for (let i = 0; i < 80; i++) {
        await page.keyboard.press("Tab");
        await page.evaluate(() => document.activeElement?.setAttribute("data-reached", ""));
      }
      const missed = await page.evaluate((sel) => [...document.querySelectorAll(sel)].filter((e) => !e.hasAttribute("data-reached")).length, targets);
      check(missed === 0, `${tag} the keyboard reaches every row and filter (${missed} missed)`);
      await shot(page, `lists${path.replaceAll("/", "-")}-${scheme}-${width}${js ? "" : "-nojs"}`);
    }
    // Enter sends the search, also without JavaScript.
    await page.goto(new URL("/runs?view=done", base).href, { waitUntil: "load" });
    await page.fill("input.search", "archive");
    await Promise.all([page.waitForURL(/q=archive/), page.press("input.search", "Enter")]);
    check(page.url().includes("view=done"), `[lists search, ${scheme}, ${width}px${js ? "" : ", no JavaScript"}] keeps the quick filter (${page.url()})`);
    await ctx.close();
  }
}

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
      label: b ? b.getAttribute("aria-label") ?? b.textContent.trim() : null,
      sun: shown(".theme-icon-sun"),
      moon: shown(".theme-icon-moon"),
      select: !!document.getElementById("theme-select"),
      visible: !!b && b.getBoundingClientRect().width > 0,
    };
  });
}

async function themeSuite() {
  // Signed out the header has the icon button, signed in the user menu has the
  // entry: both are checked.
  const cases = [false, true].flatMap((guest) => [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]].map(([s, w]) => [s, w, guest]));
  for (const [scheme, width, guest] of cases) {
    const tag = `[${scheme} system, ${width}px${guest ? ", signed out" : ""}]`;
    const options = { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } };
    const ctx = guest ? await browser.newContext(options) : await newContext(browser, base, options);
    const labelFor = (to) => guest ? `Switch to ${to} theme` : `${to[0].toUpperCase()}${to.slice(1)} theme`;
    const open = async (p) => { if (!guest) await openNav(p, "#theme-toggle"); };
    const page = await ctx.newPage();
    await page.goto(base + (guest ? "/" : "/admin"), { waitUntil: "load" });

    if (!guest) check(!(await themeState(page)).visible, `${tag} the theme entry is inside the closed menu`);
    if (width < 500) await headerEnd(page, tag, guest);
    await open(page);
    let s = await themeState(page);
    check(!s.select, `${tag} no theme dropdown`);
    check(s.visible, `${tag} theme toggle visible ${guest ? "without opening a menu" : "in the open menu"}`);
    check(s.stored === null && s.dataTheme === "", `${tag} first visit follows the browser (stored ${s.stored}, data-theme "${s.dataTheme}")`);
    const firstBg = s.bg;
    const next = scheme === "light" ? "dark" : "light";
    check(s.label === labelFor(next), `${tag} ${scheme}: label "${s.label}"`);
    if (guest) check(scheme === "light" ? s.moon && !s.sun : s.sun && !s.moon, `${tag} ${scheme}: ${scheme === "light" ? "moon" : "sun"} shown`);
    await shot(page, `theme-${scheme}-${width}-before`);

    // Click with the mouse.
    await click(page, "#theme-toggle", tag);
    s = await themeState(page);
    const other = scheme === "light" ? "dark" : "light";
    check(s.stored === other && s.dataTheme === other, `${tag} click switches to ${other} (stored ${s.stored}, data-theme "${s.dataTheme}")`);
    check(s.bg !== firstBg, `${tag} click changes the colours (${firstBg} -> ${s.bg})`);
    check(s.label === labelFor(scheme), `${tag} label after click "${s.label}"`);
    if (!guest) check(s.visible, `${tag} switching the theme leaves the menu open`);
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
    await open(page);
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
    await openNav(page, "#theme-toggle");
    let s = await themeState(page);
    check(s.dataTheme === "", `[stored system, ${scheme} system] follows the browser (data-theme "${s.dataTheme}")`);
    const want = scheme === "light" ? "dark" : "light";
    check(s.label === `${want[0].toUpperCase()}${want.slice(1)} theme`, `[stored system, ${scheme} system] label "${s.label}"`);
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
    await openNav(b, "#theme-toggle");
    await click(b, "#theme-toggle", "[two tabs]");
    await a.waitForFunction(() => document.documentElement.dataset.theme === "dark", null, { timeout: 3000 }).catch(() => {});
    const s = await themeState(a);
    check(s.dataTheme === "dark" && s.label === "Light theme", `[two tabs] other tab switches to dark: this tab data-theme "${s.dataTheme}", label "${s.label}"`);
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

// clientsSuite: the clients table of the admin page. A client with every right
// (two actions and ten rights) must not make its row tall: the rights sit in
// chips that wrap in the full width of the card, in both colour schemes at
// 1280 px and in the phone layout at 390 px, without sideways scrolling.
// APPROK_UI_CLIENT names the seeded client.
async function clientsSuite() {
  const maxRowRem = { 1280: 11.5, 390: 23.5 };
  for (const scheme of ["light", "dark"]) {
    for (const width of [1280, 390]) {
      const tag = `[${scheme}, ${width}px]`;
      const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
      const page = await ctx.newPage();
      await page.goto(base + "/admin", { waitUntil: "load" });
      const info = await page.evaluate((name) => {
        const rem = parseFloat(getComputedStyle(document.documentElement).fontSize);
        const row = [...document.querySelectorAll("table.clients tr")].slice(1).find((tr) => tr.cells[0].textContent.trim() === name);
        if (!row) return null;
        const cell = row.querySelector('td[data-label="Rights"]');
        const chips = [...cell.querySelectorAll("li")];
        const rows = new Set(chips.map((c) => Math.round(c.getBoundingClientRect().top)));
        return {
          rowRem: row.getBoundingClientRect().height / rem,
          cellWidth: cell.getBoundingClientRect().width,
          cellRem: cell.getBoundingClientRect().height / rem,
          cells: [...row.cells].map((td) => `${td.className || td.dataset.label} ${(td.getBoundingClientRect().height / rem).toFixed(1)}`).join(", "),
          chips: chips.length,
          chipLines: rows.size,
          chipRight: Math.max(...chips.map((c) => c.getBoundingClientRect().right)),
          scrollWidth: document.documentElement.scrollWidth,
          innerWidth,
        };
      }, suitePath);
      check(!!info, `${tag} the clients table lists ${suitePath}`);
      if (!info) { await ctx.close(); continue; }
      console.log(`     ${tag} row ${info.rowRem.toFixed(1)} rem, rights cell ${Math.round(info.cellWidth)} px x ${info.cellRem.toFixed(1)} rem, ${info.chips} chips on ${info.chipLines} line(s); cells (rem): ${info.cells}`);
      check(info.chips === 12, `${tag} the rights are 12 separate chips (${info.chips})`);
      check(info.chipLines <= (width >= 1000 ? 2 : 6), `${tag} the chips fill ${info.chipLines} line(s) of the cell`);
      check(info.rowRem <= maxRowRem[width], `${tag} the row of the client is ${info.rowRem.toFixed(1)} rem high (at most ${maxRowRem[width]})`);
      check(info.chipRight <= info.innerWidth, `${tag} the chips stay inside the viewport (${Math.round(info.chipRight)} of ${info.innerWidth})`);
      check(info.scrollWidth <= info.innerWidth, `${tag} no horizontal page scroll (${info.scrollWidth} > ${info.innerWidth})`);
      await shot(page, `clients-${scheme}-${width}`);
      await ctx.close();
    }
  }
}

// argsSuite: an approval with a long script argument (three parts: 60 and 45
// lines, and one very long line; the first ends with markup) on a phone and
// on a desktop.
async function argsSuite() {
  for (const width of [390, 1280]) {
    const tag = `[${width}px]`;
    const ctx = await newContext(browser, base, { viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    const visible = (sel) => page.evaluate((s) => { const el = document.querySelector(s); return !!el && el.checkVisibility(); }, sel);

    const info = await page.evaluate(() => {
      const parts = [...document.querySelectorAll(".args .arg-part")];
      const more = [...document.querySelectorAll(".args details.arg-more")];
      return {
        title: document.querySelector(".args h3")?.textContent,
        summary: document.querySelector(".args .args-summary")?.innerText.replace(/\s+/g, " ").trim(),
        parts: parts.length,
        chips: parts.map((p) => p.querySelector(".ribbon span:not(.r)")?.textContent.trim().toLowerCase()),
        more: more.length,
        moreOpen: more.filter((d) => d.open).length,
        labels: more.map((d) => d.querySelector("summary .more-closed")?.textContent.trim()),
        openLabels: more.map((d) => [...d.querySelector("summary").querySelectorAll("span")].filter((x) => getComputedStyle(x).display !== "none").map((x) => x.textContent.trim()).join("|")),
        raw: !!document.querySelector(".args details.arg-raw"),
        rawOpen: !!document.querySelector(".args details.arg-raw")?.open,
        // A real line break: the first block shows the script on several lines.
        firstLines: document.querySelector(".args .arg-part pre.code")?.innerText.split("\n").length,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth,
        scrollHeight: document.documentElement.scrollHeight,
        innerHeight,
        xss: window.__xss === undefined && !document.querySelector(".args img"),
      };
    });
    check(info.title === "Arguments", `${tag} Arguments heading`);
    check(/Server box Tool exec Parts 3 Size [\d.]+ (bytes|KiB)/.test(info.summary || ""), `${tag} summary "${info.summary}"`);
    check(info.parts === 3 && info.chips.join() === "reversible,safe,irreversible", `${tag} three part cards with category badges (${info.chips})`);
    check(info.more === 2 && info.moreOpen === 2, `${tag} the two long scripts are expanded by default (${info.more} toggles, ${info.moreOpen} open)`);
    check(info.openLabels.every((l) => l === "Show less"), `${tag} an open toggle says "Show less": ${info.openLabels}`);
    check(info.labels[0] === "Show all (61 lines)" && info.labels[1] === "Show all (45 lines)", `${tag} toggles say how many lines: ${info.labels}`);
    check(info.raw && !info.rawOpen, `${tag} "Show raw" is there and closed`);
    check(info.firstLines >= 10, `${tag} the code has real line breaks (${info.firstLines} lines)`);
    check(info.scrollWidth <= info.innerWidth, `${tag} no horizontal page scroll (${info.scrollWidth} > ${info.innerWidth})`);
    check(info.xss, `${tag} markup in the arguments is text, nothing ran`);
    await shot(page, `args-${width}-expanded`);

    // Expanded: the whole script is shown, the last line included.
    check(await visible(".args details.arg-more pre"), `${tag} the rest of a long value is shown by default`);
    check(await page.evaluate(() => document.querySelector(".args details.arg-more").parentElement.innerText.includes("echo last-line-marker")), `${tag} the last line of the long script is shown`);
    // On a phone the decision bar sticks
    // to the bottom, so the buttons are reachable without scrolling; on a wide
    // screen they sit at the end of the page, one scroll away.
    if (width >= 500) await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const bar = await page.evaluate(() => {
      const out = {};
      for (const name of ["Approve", "Deny"]) {
        const b = [...document.querySelectorAll(".actionbar button")].find((x) => x.textContent.trim() === name);
        if (!b) { out[name] = null; continue; }
        const r = b.getBoundingClientRect();
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        out[name] = { inView: r.top >= 0 && r.bottom <= innerHeight, hit: at === b || b.contains(at), height: r.height };
      }
      return out;
    });
    for (const name of ["Approve", "Deny"]) {
      const b = bar[name];
      check(!!b && b.inView && b.hit, `${tag} ${name} is reachable${width < 500 ? " without scrolling" : " at the end of the page"}`);
    }

    // A click on the toggle folds the value away, the next click opens it again.
    await page.evaluate(() => window.scrollTo(0, 0));
    const before = await page.evaluate(() => document.documentElement.scrollHeight);
    if (await click(page, ".args details.arg-more > summary", tag)) {
      const folded = await page.evaluate(() => {
        const d = document.querySelector(".args details.arg-more");
        return { open: d.open, rest: d.querySelector("pre").checkVisibility(), scrollHeight: document.documentElement.scrollHeight, label: [...d.querySelector("summary").querySelectorAll("span")].filter((x) => getComputedStyle(x).display !== "none").map((x) => x.textContent.trim()).join("|") };
      });
      check(!folded.open && !folded.rest, `${tag} click folds the value away`);
      check(folded.label === "Show all (61 lines)", `${tag} a folded toggle says "${folded.label}"`);
      check(folded.scrollHeight < before, `${tag} the page shrinks when a value is folded (${before} -> ${folded.scrollHeight})`);
      await shot(page, `args-${width}-folded`);
      await click(page, ".args details.arg-more > summary", tag);
      check(await page.evaluate(() => document.querySelector(".args details.arg-more").open), `${tag} a second click opens it again`);
    }

    // Keyboard: focus the second toggle and open it with Enter, close with Space.
    const second = page.locator(".args details.arg-more").nth(1).locator("summary");
    await second.focus();
    await page.keyboard.press("Enter");
    check(await page.evaluate(() => !document.querySelectorAll(".args details.arg-more")[1].open), `${tag} Enter folds the second value`);
    await page.keyboard.press("Space");
    check(await page.evaluate(() => document.querySelectorAll(".args details.arg-more")[1].open), `${tag} Space opens it again`);
    const focus = await page.evaluate(() => { const st = getComputedStyle(document.activeElement); return st.outlineStyle !== "none" && parseFloat(st.outlineWidth) >= 2; });
    check(focus, `${tag} the toggle shows keyboard focus`);
    if (width < 500) {
      const h = await second.evaluate((el) => el.getBoundingClientRect().height);
      check(h >= 44, `${tag} toggle touch target ${Math.round(h)}px >= 44px`);
    }

    // The raw text: closed first, then the exact JSON with its escapes.
    if (await click(page, ".args details.arg-raw > summary", tag)) {
      const raw = await page.evaluate(() => document.querySelector(".args details.arg-raw pre").innerText);
      check(raw.startsWith('{"parts":[{"category":"reversible"') && raw.includes("\\n"), `${tag} raw view shows the JSON text with escaped line breaks`);
    }
    check(!(await visible(".args details.arg-raw:not([open]) pre")), `${tag} raw text hidden while closed`);
    await ctx.close();
  }
}


// nestedSuite: the arguments of a call_tool call, whose "arguments" value is
// the JSON text of the inner tool's arguments, and the status of a decided
// approval.
async function nestedSuite() {
  for (const width of [390, 1280]) {
    const tag = `[nested ${width}px]`;
    const ctx = await newContext(browser, base, { viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(new URL(nestedPath, base).href, { waitUntil: "load" });
    const info = await page.evaluate(() => {
      const nested = document.querySelector(".args .arg-nested");
      const parts = nested ? [...nested.querySelectorAll(".arg-part")] : [];
      const json = nested && nested.querySelector(":scope > details.arg-json");
      return {
        nested: !!nested,
        parts: parts.length,
        chip: parts[0]?.querySelector(".ribbon span:not(.r)")?.textContent.trim().toLowerCase(),
        codeLines: parts[0]?.querySelector("pre.code")?.innerText.split("\n").length,
        oneString: !!nested?.querySelector(".arg-text pre")?.innerText.startsWith('{"parts"'),
        json: !!json,
        jsonOpen: !!json?.open,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth,
        xss: window.__xss === undefined && !document.querySelector(".args img") && !document.querySelector(".args script"),
      };
    });
    check(info.nested, `${tag} the nested JSON string is shown as a structure`);
    check(info.parts === 1 && info.chip === "reversible", `${tag} the inner tool's part is a card with its badge (${info.parts}, ${info.chip})`);
    check(info.codeLines >= 10, `${tag} the inner code has real line breaks (${info.codeLines} lines)`);
    check(!info.oneString, `${tag} the nested JSON is not shown as one string`);
    check(info.json && !info.jsonOpen, `${tag} the JSON text of the nested document is available and closed`);
    check(info.scrollWidth <= info.innerWidth, `${tag} no horizontal page scroll (${info.scrollWidth} > ${info.innerWidth})`);
    check(info.xss, `${tag} markup inside the nested JSON string is text, nothing ran`);
    await shot(page, `args-nested-${width}`);

    await page.goto(new URL(decidedPath, base).href, { waitUntil: "load" });
    const status = await page.evaluate(() => [...document.querySelectorAll("dl.kv dt")].find((d) => d.textContent.trim() === "Status")?.nextElementSibling?.innerText.replace(/\s+/g, " ").trim());
    check(!!status && /· approved$/.test(status) && !status.includes("approval approved"), `${tag} decided approval status "${status}"`);
    await ctx.close();
  }
}

// The navigation of every page leads to the status page (no version footer),
// which lists the build, the checks and the update hint. Checked on a phone
// (menu opened with its button) and on a desktop.
async function statusSuite() {
  for (const width of [1280, 390]) {
    const tag = `[${width}px]`;
    const ctx = await newContext(browser, base, { viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    for (const path of ["/", "/actions", "/status"]) {
      await page.goto(base + path, { waitUntil: "load" });
      await openNav(page, 'nav[aria-label="Main"] a[href="/status"]');
      const f = await page.evaluate(() => {
        const a = document.querySelector('nav[aria-label="Main"] a[href="/status"]');
        if (!a) return null;
        const r = a.getBoundingClientRect();
        return { text: a.textContent.trim(), current: a.getAttribute("aria-current"), visible: r.width > 0 && r.height > 0, left: r.left, right: r.right, height: r.height, footer: !!document.querySelector("footer"), version: document.body.innerText.includes("v9.8.7"), scrollWidth: document.documentElement.scrollWidth, innerWidth };
      });
      check(!!f, `${tag} ${path}: the navigation has a status link`);
      if (!f) continue;
      check(f.text === "Status" && f.visible, `${tag} ${path}: the status link "${f.text}" is visible`);
      check(f.current === (path === "/status" ? "page" : null), `${tag} ${path}: aria-current is ${f.current}`);
      check(f.left >= 0 && f.right <= f.innerWidth && (width > 500 || f.height >= 44), `${tag} ${path}: the status link is inside the viewport (${Math.round(f.height)}px high)`);
      check(!f.footer, `${tag} ${path}: there is no footer`);
      check(path === "/status" ? f.version : !f.version, `${tag} ${path}: the version ${path === "/status" ? "is" : "is not"} shown`);
      check(f.scrollWidth <= f.innerWidth, `${tag} ${path}: no horizontal page scroll (${f.scrollWidth} > ${f.innerWidth})`);
    }
    await page.goto(base + "/", { waitUntil: "load" });
    await openNav(page, 'nav[aria-label="Main"] a[href="/status"]');
    await page.click('nav[aria-label="Main"] a[href="/status"]');
    await page.waitForURL("**/status");
    const info = await page.evaluate(() => {
      const kv = Object.fromEntries([...document.querySelectorAll("dl.kv dt")].map((dt) => [dt.textContent.trim(), dt.nextElementSibling.innerText.replace(/\s+/g, " ").trim()]));
      const lights = Object.fromEntries([...document.querySelectorAll(".light-list li")].map((li) => [li.querySelector(".light-label").textContent.trim(), li.querySelector(".light").innerText.replace(/\s+/g, " ").trim()]));
      const upd = document.getElementById("status-updates");
      return { h1: document.querySelector("h1")?.textContent.trim(), kv, lights, update: upd ? upd.parentElement.innerText.replace(/\s+/g, " ").trim() : "", updateLink: upd ? upd.parentElement.querySelector("a")?.getAttribute("href") : "", scrollWidth: document.documentElement.scrollWidth, innerWidth, text: document.body.innerText };
    });
    check(info.h1 === "Status", `${tag} the navigation link opens the status page`);
    check(info.kv.Version === "v9.8.7", `${tag} version ${info.kv.Version}`);
    check(info.kv.Commit === "0123456789ab", `${tag} commit ${info.kv.Commit}`);
    check(info.kv.Built === "2026-12-13 10:20 UTC", `${tag} built ${info.kv.Built}`);
    check(/^\d+ (s|min \d+ s) \(since \d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC\)$/.test(info.kv["Running for"] || ""), `${tag} uptime "${info.kv["Running for"]}"`);
    check(/ok$/.test(info.lights.Database || ""), `${tag} database light "${info.lights.Database}"`);
    check(/off$/.test(info.lights["Web Push"] || ""), `${tag} push light "${info.lights["Web Push"]}"`);
    check(/newer version is available: v99\.0\.0/.test(info.update) && info.updateLink === "https://github.com/WackEarl/approk/releases/tag/v99.0.0", `${tag} update hint "${info.update}"`);
    check(info.scrollWidth <= info.innerWidth, `${tag} no horizontal page scroll (${info.scrollWidth} > ${info.innerWidth})`);
    check(!/\/data|\/archive|token|secret|password/i.test(info.text.replace(/^[\s\S]*?Status/, "")), `${tag} no paths or secrets on the page`);
    await shot(page, `status-${width}`);
    await ctx.close();
  }
}

// templateSuite: "Save as template…" on the run page of an approved ad-hoc
// run is a closed box at the end of the page. suitePath is the approval page
// with the hint (and its link #template), nestedPath the run page of the
// closest approved run. The link opens the box and scrolls to it; the
// keyboard opens and closes it; without JavaScript the link ends at the
// closed box and the box still opens.
async function templateSuite() {
  for (const width of [390, 1280]) {
    const tag = `[${width}px]`;
    const height = width < 500 ? 844 : 800;
    const ctx = await newContext(browser, base, { viewport: { width, height } });
    const page = await ctx.newPage();
    const state = () => page.evaluate(() => {
      const d = document.getElementById("template");
      const log = document.querySelector("pre.log");
      const r = d && d.getBoundingClientRect();
      return {
        tag: d?.tagName, open: !!d?.open,
        formShown: !!d && d.querySelector("form").checkVisibility(),
        summaryShown: !!d && d.querySelector("summary").checkVisibility(),
        top: r ? r.top : -1, bottom: r ? r.bottom : -1,
        belowLog: !!(d && log) && d.getBoundingClientRect().top + scrollY > log.getBoundingClientRect().bottom + scrollY,
        last: !!d && !d.nextElementSibling,
        proposal: d?.querySelector('input[name="id"]')?.value,
        scrollWidth: document.documentElement.scrollWidth, innerWidth, innerHeight,
      };
    });

    // The run page: a closed box below the log, one summary line.
    await page.goto(new URL(nestedPath, base).href, { waitUntil: "load" });
    let s = await state();
    check(s.tag === "DETAILS" && !s.open && s.summaryShown && !s.formShown, `${tag} the box is a closed <details> with a visible summary`);
    check(s.belowLog && s.last, `${tag} the box comes after the log, as the last element of the page`);
    check(s.proposal === "deploy", `${tag} the Action ID is proposed from the title ("${s.proposal}")`);
    check(s.scrollWidth <= s.innerWidth, `${tag} no horizontal page scroll (${s.scrollWidth} > ${s.innerWidth})`);
    await shot(page, `template-closed-${width}`);

    // Keyboard: Enter on the summary opens it, Space closes it again.
    await page.focus("#template > summary");
    await page.keyboard.press("Enter");
    s = await state();
    check(s.open && s.formShown, `${tag} Enter on the summary opens the box`);
    await page.keyboard.press("Space");
    s = await state();
    check(!s.open && !s.formShown, `${tag} Space on the summary closes the box`);

    // The link of the hint opens the box and scrolls to it.
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    if (await click(page, 'a:has-text("Save it as a template")', tag)) {
      await page.waitForURL("**/runs/*#template");
      await page.waitForFunction(() => document.getElementById("template")?.open === true, null, { timeout: 3000 }).catch(() => {});
      s = await state();
      check(s.open && s.formShown, `${tag} the link opens the box`);
      check(s.top >= 0 && s.top < s.innerHeight, `${tag} the link scrolls the box into view (top ${Math.round(s.top)} of ${s.innerHeight})`);
      check(await page.locator('#template input[name="id"]').isVisible(), `${tag} the fields are in reach after the link`);
      await shot(page, `template-link-${width}`);
      // The same page again, address already set: the box is open on load.
      await page.reload({ waitUntil: "load" });
      s = await state();
      check(s.open, `${tag} a page loaded with #template has the box open`);
    }

    // The address changes on the page itself: the box opens as well. (A page
    // of its own: the run of the link may be this one, with the box open.)
    await page.goto("about:blank");
    await page.goto(new URL(nestedPath + "#log", base).href, { waitUntil: "load" });
    s = await state();
    check(!s.open, `${tag} #log leaves the box closed`);
    await page.evaluate(() => { location.hash = "#template"; });
    await page.waitForFunction(() => document.getElementById("template")?.open === true, null, { timeout: 3000 }).catch(() => {});
    s = await state();
    check(s.open && s.top < s.innerHeight, `${tag} a change of the hash to #template opens the box`);
    // An address that is no element, or no <details>, does nothing and breaks nothing.
    for (const hash of ["#nothing-here", "#log", "#%E0%A4%A"]) {
      await page.evaluate((h) => { location.hash = h; }, hash);
    }
    check(await page.locator("#live-note, pre.log").first().isVisible(), `${tag} odd hashes leave the page alone`);
    await ctx.close();
  }

  // Without JavaScript the link ends at the closed box, and the box opens on a click.
  const plain = await newContext(browser, base, { viewport: { width: 390, height: 844 }, javaScriptEnabled: false });
  const page = await plain.newPage();
  await page.goto(new URL(nestedPath + "#template", base).href, { waitUntil: "load" });
  const box = page.locator("#template");
  check((await box.getAttribute("open")) === null, "[no JS] the box stays closed");
  check(await box.locator("summary").isVisible(), "[no JS] the summary is at the end of the page");
  check(!(await box.locator("form").isVisible()), "[no JS] the form is hidden while the box is closed");
  await box.locator("summary").click();
  check(await box.locator('input[name="id"]').isVisible(), "[no JS] a click on the summary opens the box");
  await plain.close();
}

// The recommended answer is the first button, filled (class recommended) and
// marked for screen readers only: its visible text is just the option name,
// its accessible name ends in "(recommended)", the hidden part is at most
// 1x1 px. The other answers carry no such mark.
async function recommendedChecks(page, tag) {
  const bs = await page.evaluate(() => [...document.querySelectorAll(".choices button")].map((b) => {
    const clone = b.cloneNode(true);
    clone.querySelectorAll(".sr-only").forEach((e) => e.remove());
    return {
      rec: b.classList.contains("recommended"),
      visible: clone.textContent.trim(),
      label: b.querySelector(".choice-label") ? b.querySelector(".choice-label").textContent : null,
      marks: [...b.querySelectorAll(".sr-only")].map((e) => { const r = e.getBoundingClientRect(); return [r.width, r.height]; }),
    };
  }));
  const [first, ...rest] = bs;
  check(!!first && first.rec && rest.every((b) => !b.rec), `${tag} the recommended answer is the first button and the only one with the highlight`);
  check(!!first && first.visible === first.label && !/recommended/i.test(first.visible), `${tag} visible text is only the option name (${first && first.visible})`);
  check(!!first && first.marks.length === 1 && first.marks.every(([w, h]) => w <= 1 && h <= 1), `${tag} the screen reader mark is at most 1x1 px (${first && JSON.stringify(first.marks)})`);
  check(rest.every((b) => b.marks.length === 0 && b.visible === b.label), `${tag} the other answers have no mark and show only their name`);
  const named = page.getByRole("button", { name: /\(recommended\)$/ });
  check((await named.count()) === 1 && (await named.evaluate((el) => el.classList.contains("recommended") && el === document.querySelector(".choices button"))), `${tag} only the first button has an accessible name ending in "(recommended)"`);
}

// The same page with a style sheet that lacks button[hidden] and .choices (an
// outdated cache): nothing may show up that was not meant to, and the text of
// the recommended answer does not run together.
async function plainCssSuite() {
  const mini = "button{display:inline-block;padding:.55rem 1rem}\n.sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0; }\n";
  const tag = "[mini css, 390px]";
  const ctx = await newContext(browser, base, { colorScheme: "light", viewport: { width: 390, height: 844 }, serviceWorkers: "block" });
  let served = 0;
  await ctx.route("**/static/style.css", (route) => { served++; return route.fulfill({ status: 200, contentType: "text/css", body: mini }); });
  const page = await ctx.newPage();
  await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
  check(served > 0, `${tag} the page loaded the replacement style sheet`);
  const m = await page.evaluate(() => {
    const dummy = document.querySelector("form.answer-form > button");
    const r = dummy ? dummy.getBoundingClientRect() : null;
    // Anything in the form that takes room (more than 1x1 px) must show something.
    const empty = [...document.querySelectorAll("form.answer-form button, form.answer-form input:not([type=hidden])")].filter((el) => {
      const b = el.getBoundingClientRect();
      if (b.width <= 1 && b.height <= 1) return false;
      const text = el.tagName === "INPUT" ? "x" : el.textContent.trim();
      return text === "";
    }).length;
    return { dummy: r ? { w: r.width, h: r.height } : null, empty };
  });
  check(m.dummy !== null && m.dummy.w <= 1 && m.dummy.h <= 1, `${tag} the inert default button is at most 1x1 px (${JSON.stringify(m.dummy)})`);
  check(m.empty === 0, `${tag} no visible empty element in the form (${m.empty})`);
  await recommendedChecks(page, tag);
  await ctx.close();
}

// The pages of a decision: one big button per answer, the recommended one
// first and marked by its highlight and screen reader text, no sideways
// scrolling; an answered and an expired decision have no buttons. Paths: open,
// answered, expired.
async function decisionSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const tag = `[${scheme}, ${width}px]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    const m = await page.evaluate(() => {
      const bs = [...document.querySelectorAll(".choices button")];
      const rects = bs.map((b) => b.getBoundingClientRect());
      return {
        n: bs.length,
        heights: rects.map((r) => r.height),
        widths: rects.map((r) => r.width),
        gaps: rects.slice(1).map((r, i) => r.top - rects[i].bottom),
        main: document.getElementById("main").getBoundingClientRect().width,
        scroll: document.documentElement.scrollWidth,
        inner: window.innerWidth,
        h1: document.querySelector("h1").textContent,
      };
    });
    check(m.n === 3, `${tag} three answer buttons (${m.n})`);
    check(m.heights.every((h) => h >= 56), `${tag} every button is at least 56 px high (${m.heights.map(Math.round)})`);
    check(m.gaps.every((g) => g >= 12), `${tag} at least 12 px between the buttons (${m.gaps.map(Math.round)})`);
    if (width < 500) check(m.widths.every((w) => w >= m.main - 40), `${tag} the buttons use the full width (${m.widths.map(Math.round)} of ${Math.round(m.main)})`);
    await recommendedChecks(page, tag);
    check(m.scroll <= m.inner, `${tag} no sideways scrolling (${m.scroll} > ${m.inner})`);
    check(m.h1.length > 0, `${tag} the question is the heading`);
    // Keyboard: Tab from the comment field reaches the checkbox of the
    // option "go to the next open decision", and the next Tab the buttons,
    // with a visible focus.
    await page.locator('input[name="comment"]').focus();
    await page.keyboard.press("Tab");
    check(await page.evaluate(() => document.activeElement.name === "auto_next"), `${tag} Tab from the comment reaches the checkbox`);
    await page.keyboard.press("Tab");
    const f = await page.evaluate(() => {
      const el = document.activeElement;
      const s = getComputedStyle(el);
      return { isChoice: el.classList.contains("choice"), outline: s.outlineStyle !== "none" && parseFloat(s.outlineWidth) >= 2 };
    });
    check(f.isChoice && f.outline, `${tag} Tab reaches the first answer with a visible focus`);
    // Enter (on a phone: the Go/Send key) in the comment field must not answer
    // with the first option: the inert default button of the form takes it.
    const posts = [];
    const onRequest = (rq) => { if (rq.method() !== "GET") posts.push(`${rq.method()} ${rq.url()}`); };
    page.on("request", onRequest);
    await page.locator('input[name="comment"]').fill("only a comment");
    await page.keyboard.press("Enter");
    await page.waitForTimeout(600);
    page.off("request", onRequest);
    const after = await page.evaluate(() => ({
      n: document.querySelectorAll(".choices button").length,
      text: document.body.innerText,
      comment: document.querySelector('input[name="comment"]') ? document.querySelector('input[name="comment"]').value : null,
      first: document.querySelector("form.answer-form")?.firstElementChild?.outerHTML ?? "(no form)",
    }));
    check(posts.length === 0, `${tag} Enter in the comment field sends nothing (${posts.join(", ")})`);
    check(after.n === 3 && !after.text.includes("Answered:") && after.comment === "only a comment", `${tag} Enter in the comment field does not answer: still three buttons, no "Answered:" (${after.n})`);
    // Enter on the checkbox must not answer either.
    posts.length = 0;
    page.on("request", onRequest);
    await page.locator('[name="auto_next"]').focus();
    await page.keyboard.press("Enter");
    await page.waitForTimeout(600);
    page.off("request", onRequest);
    const boxed = await page.evaluate(() => ({ n: document.querySelectorAll(".choices button").length, text: document.body.innerText }));
    check(posts.length === 0, `${tag} Enter on the checkbox sends nothing (${posts.join(", ")})`);
    check(boxed.n === 3 && !boxed.text.includes("Answered:"), `${tag} Enter on the checkbox does not answer: still three buttons, no "Answered:" (${boxed.n})`);
    check(/^<button type="submit" class="sr-only" disabled="" hidden="" tabindex="-1" aria-hidden="true"><\/button>$/.test(after.first), `${tag} the first child of the form is the inert default button (${after.first})`);
    // The dummy must not be visible (a button rule once overrode [hidden]).
    const dummy = await page.evaluate(() => {
      const el = document.querySelector("form.answer-form > button");
      return el ? { display: getComputedStyle(el).display, width: el.getBoundingClientRect().width } : null;
    });
    check(dummy !== null && dummy.display === "none" && dummy.width === 0, `${tag} the inert default button is not displayed (${JSON.stringify(dummy)})`);
    await page.locator('input[name="comment"]').fill("");
    await shot(page, `decision-open-${scheme}-${width}`);

    for (const [path, what] of [[nestedPath, "answered"], [decidedPath, "expired"]]) {
      await page.goto(new URL(path, base).href, { waitUntil: "load" });
      const n = await page.locator(".choices button, form.answer-form").count();
      const scroll = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
      check(n === 0, `${tag} ${what}: no buttons`);
      check(scroll, `${tag} ${what}: no sideways scrolling`);
      if (what === "answered") check((await page.locator('[role="status"][aria-live="polite"]').innerText()).startsWith("Answered:"), `${tag} answered: the confirmation is a live region`);
      await shot(page, `decision-${what}-${scheme}-${width}`);
    }
    await page.goto(new URL("/decisions", base).href, { waitUntil: "load" });
    check(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${tag} the list has no sideways scrolling`);
    await shot(page, `decision-list-${scheme}-${width}`);
    await ctx.close();
  }
}

// The inbox at 390 px and 1280 px, light and dark: no sideways scrolling,
// every meta line on one line, the time left on every approval, no ID on an
// ad-hoc one, "Mark all as read" a 44 px target, the sections in order. Path: the inbox, filled with approvals, decisions and
// new documents.
async function inboxSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const tag = `[inbox ${scheme}, ${width}px]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    const m = await page.evaluate(() => {
      const btn = [...document.querySelectorAll("main button")].find((b) => b.textContent.trim() === "Mark all as read");
      const r = btn ? btn.getBoundingClientRect() : null;
      return {
        scroll: document.documentElement.scrollWidth,
        inner: window.innerWidth,
        h1: document.querySelector("h1").textContent.trim(),
        h2: [...document.querySelectorAll("main h2")].map((h) => h.firstChild.textContent.trim()),
        decisions: document.querySelectorAll('a.card.item[href^="/decisions/"]').length,
        approvals: document.querySelectorAll('a.card.item[href^="/approvals/"]').length,
        documents: document.querySelectorAll('a.card.item[href^="/documents/"]').length,
        metas: [...document.querySelectorAll(".item-meta")].map((e) => e.scrollHeight <= e.clientHeight + 1),
        ids: [...document.querySelectorAll(".item-id")].map((e) => e.textContent.trim()),
        left: [...document.querySelectorAll('a.card.item[href^="/approvals/"] .item-meta > span:last-child')].map((e) => ({ text: e.textContent.trim(), whole: e.scrollWidth <= e.clientWidth })),
        button: r ? { w: r.width, h: r.height } : null,
        indent: r ? r.left - document.querySelector('a.card.item[href^="/documents/"]').getBoundingClientRect().left : null,
        margin: btn ? getComputedStyle(btn).marginLeft : null,
      };
    });
    check(m.scroll === m.inner && m.inner === width, `${tag} no sideways scrolling (${m.scroll} vs ${m.inner})`);
    check(m.h1 === "Inbox", `${tag} the heading is Inbox (${m.h1})`);
    check(JSON.stringify(m.h2) === JSON.stringify(["Approvals", "Decisions", "New documents"]), `${tag} the sections in order (${m.h2})`);
    check(m.decisions === 5 && m.approvals === 4 && m.documents === 3, `${tag} 5 decisions, 4 approvals, 3 documents (${m.decisions}, ${m.approvals}, ${m.documents})`);
    check(m.metas.length === 12 && m.metas.every(Boolean), `${tag} every meta line is one line (${m.metas.length} lines)`);
    check(JSON.stringify(m.ids) === JSON.stringify(["hello"]), `${tag} only the fixed action shows its ID (${m.ids})`);
    check(m.left.length === 4 && m.left.every((l) => /^in \d+ (h \d+ )?min$/.test(l.text) && l.whole), `${tag} every approval shows the whole time left (${JSON.stringify(m.left)})`);
    check(m.button !== null && m.button.h >= 44 && m.button.w >= 44, `${tag} Mark all as read is at least 44 px (${JSON.stringify(m.button)})`);
    check(m.indent !== null && Math.abs(m.indent) < 0.5, `${tag} Mark all as read is flush left with the cards (indent ${m.indent} px, margin-left ${m.margin})`);
    await shot(page, `inbox-${scheme}-${width}`);
    await ctx.close();
  }
}

// The form "Request review" of the approval page is a normal card at 390 px and
// 1280 px, light and dark: a block as wide as the column, with the select and
// the button inside it, one below the other. Path: an open approval with a
// client that may review.
async function reviewFormSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const tag = `[review-form ${scheme}, ${width}px]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    const m = await page.evaluate(() => {
      const form = document.querySelector('form[action$="/reviews"]');
      if (!form) return null;
      const box = (el) => {
        const r = el.getBoundingClientRect();
        return { left: r.left, right: r.right, top: r.top, bottom: r.bottom };
      };
      const parent = getComputedStyle(form.parentElement);
      return {
        display: getComputedStyle(form).display,
        width: form.getBoundingClientRect().width,
        column: form.parentElement.clientWidth - parseFloat(parent.paddingLeft) - parseFloat(parent.paddingRight),
        form: box(form),
        select: box(form.querySelector("select")),
        button: box(form.querySelector("button")),
        scroll: document.documentElement.scrollWidth,
        inner: window.innerWidth,
      };
    });
    check(m !== null, `${tag} the approval page has the review form`);
    if (m) {
      const inside = (b) => b.left >= m.form.left && b.right <= m.form.right && b.top >= m.form.top && b.bottom <= m.form.bottom;
      check(m.display === "block", `${tag} display: ${m.display}`);
      check(Math.abs(m.width - m.column) <= 1, `${tag} the card is as wide as the column (${m.width} vs ${m.column})`);
      check(inside(m.select) && inside(m.button), `${tag} select and button are inside the card`);
      check(m.button.top >= m.select.bottom, `${tag} the button is below the select (${Math.round(m.button.top - m.select.bottom)} px)`);
      check(m.scroll === m.inner, `${tag} no sideways scrolling (${m.scroll} vs ${m.inner})`);
    }
    await shot(page, `review-form-${scheme}-${width}`);
    await ctx.close();
  }
}

// What the reviews say on the approval page, at 390 px and 1280 px, light and
// dark: the line under the title is in view without scrolling, the one at the
// buttons too on a phone (none when all is ok), both lead to the reviews.
// Paths: open approvals with ?state=<class of the line>.
async function reviewStatusSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const phone = width < 500;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: phone ? 844 : 800 } });
    const page = await ctx.newPage();
    for (const path of process.argv.slice(4)) {
      const url = new URL(path, base);
      const state = url.searchParams.get("state");
      const tag = `[review-status ${state} ${scheme}, ${width}px]`;
      await page.goto(url.href, { waitUntil: "load" });
      const m = await page.evaluate(() => {
        const box = (el) => {
          if (!el) return null;
          const r = el.getBoundingClientRect();
          return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, w: r.width, h: r.height };
        };
        const button = (name) => box([...document.querySelectorAll(".actionbar button")].find((b) => b.textContent.trim() === name));
        // Room between the edges of a line and its first and last text. Text
        // that the comment cuts off does not count.
        const room = (el) => {
          if (!el) return null;
          const outer = el.getBoundingClientRect();
          let top = Infinity;
          let bottom = -Infinity;
          const texts = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
          while (texts.nextNode()) {
            if (!texts.currentNode.data.trim()) continue;
            const cut = texts.currentNode.parentElement.closest(".reviewcomment")?.getBoundingClientRect().bottom ?? Infinity;
            const range = document.createRange();
            range.selectNodeContents(texts.currentNode);
            for (const r of range.getClientRects()) {
              top = Math.min(top, r.top);
              bottom = Math.max(bottom, Math.min(r.bottom, cut));
            }
          }
          return { top: top - outer.top, bottom: outer.bottom - bottom };
        };
        const comment = document.querySelector(".reviewcomment");
        return {
          upper: box(document.querySelector(".summary .reviewbox")),
          upperClass: document.querySelector(".summary .reviewbox")?.className,
          upperLink: box(document.querySelector(".summary .reviewlink")),
          lower: box(document.querySelector(".actionbar .reviewlink")),
          upperRoom: room(document.querySelector(".summary .reviewbox")),
          lowerRoom: room(document.querySelector(".actionbar .reviewlink")),
          comment: comment && { h: comment.clientHeight, line: parseFloat(getComputedStyle(comment).lineHeight) },
          deny: button("Deny"),
          approve: button("Approve"),
          scroll: document.documentElement.scrollWidth,
          inner: window.innerWidth,
          height: window.innerHeight,
        };
      });
      const inView = (b) => !!b && b.top >= 0 && b.bottom <= m.height && b.left >= 0 && b.right <= m.inner;
      check(inView(m.upper) && m.upperClass === `reviewbox ${state}`, `${tag} the line under the title is in view (${JSON.stringify(m.upper)}, ${m.upperClass})`);
      check(!!m.upperLink && m.upperLink.h >= 44, `${tag} its link is at least 44 px high (${m.upperLink?.h})`);
      const roomy = (r) => !!r && r.top >= 4 && r.bottom >= 4;
      check(roomy(m.upperRoom), `${tag} the text under the title is at least 4 px from the edges (${JSON.stringify(m.upperRoom)})`);
      if (state !== "succeeded") check(roomy(m.lowerRoom), `${tag} the text at the buttons is at least 4 px from the edges (${JSON.stringify(m.lowerRoom)})`);
      if (state === "succeeded") {
        check(m.lower === null, `${tag} no line at the buttons`);
      } else {
        check(!!m.lower && m.lower.h >= 44, `${tag} the link at the buttons is at least 44 px high (${m.lower?.h})`);
        check(!!m.lower && m.lower.bottom <= m.deny.top, `${tag} it is above the buttons`);
        if (phone) check(inView(m.lower), `${tag} the line at the buttons is in view (${JSON.stringify(m.lower)})`);
      }
      if (state === "failed") check(!!m.comment && m.comment.h <= 2 * m.comment.line + 1, `${tag} the comment has at most two lines (${JSON.stringify(m.comment)})`);
      if (phone) check(Math.abs(m.deny.w - m.approve.w) < 1 && Math.abs(m.deny.top - m.approve.top) < 1, `${tag} Deny and Approve are the same width, side by side (${m.deny.w}, ${m.approve.w})`);
      check(m.scroll === m.inner, `${tag} no sideways scrolling (${m.scroll} vs ${m.inner})`);
      await shot(page, `review-status-${state}-${scheme}-${width}`);
      if (shots) await page.screenshot({ path: join(shots, `review-status-${state}-${scheme}-${width}-view.png`) });
      for (const where of state === "succeeded" ? [".summary"] : [".summary", ".actionbar"]) {
        await page.goto(url.href, { waitUntil: "load" });
        if (!(await click(page, `${where} .reviewlink`, tag))) continue;
        await page.waitForFunction(() => location.hash === "#reviews", null, { timeout: 3000 }).catch(() => {});
        const seen = await page.evaluate(() => {
          const r = document.getElementById("reviews").getBoundingClientRect();
          const top = document.elementFromPoint(r.left + 5, r.top + r.height / 2);
          return { hash: location.hash, top: r.top, bottom: r.bottom, uncovered: top?.id === "reviews" };
        });
        check(seen.hash === "#reviews" && seen.top >= 0 && seen.bottom <= m.height && seen.uncovered, `${tag} the link in ${where} leads to the reviews (${JSON.stringify(seen)})`);
      }
    }
    await ctx.close();
  }
}

// The tag about similar earlier approvals, at 390 px and 1280 px, light and
// dark, with and without JavaScript: in view without scrolling, a link of at
// least 44 px that leads to the box, and no sideways scrolling, neither on the
// approval page nor in the inbox. Paths: open approvals with ?case=<name>.
async function similarTagSuite() {
  const variants = [];
  for (const js of [true, false]) for (const scheme of ["light", "dark"]) for (const width of [1280, 390]) variants.push([js, scheme, width]);
  for (const [js, scheme, width] of variants) {
    const height = width < 500 ? 844 : 800;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    const noScroll = async (tag) => {
      const w = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, client: document.documentElement.clientWidth }));
      check(w.scroll <= w.client, `${tag} no sideways scrolling (${w.scroll} vs ${w.client})`);
    };
    for (const path of process.argv.slice(4)) {
      const url = new URL(path, base);
      const name = url.searchParams.get("case");
      const tag = `[similar-tag ${name} ${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
      await page.goto(url.href, { waitUntil: "load" });
      const m = await page.evaluate(() => {
        const box = (sel) => {
          const r = document.querySelector(sel)?.getBoundingClientRect();
          return r && { left: r.left, right: r.right, top: r.top, bottom: r.bottom, h: r.height };
        };
        return { link: box(".summary .similarlink"), chip: box(".summary .similarlink .chip"), text: document.querySelector(".similarlink .chip")?.textContent, bar: box(".actionbar") };
      });
      const floor = Math.min(height, m.bar?.top ?? height); // the decision bar sticks to the bottom of a phone
      check(!!m.link && m.link.top >= 0 && m.link.bottom <= floor && m.link.left >= 0 && m.link.right <= width, `${tag} the tag "${m.text}" is in view (${JSON.stringify(m.link)}, up to ${floor})`);
      check(!!m.link && m.link.h >= 44, `${tag} it is at least 44 px high (${m.link?.h})`);
      check(!!m.chip && !!m.link && m.chip.left >= m.link.left && m.chip.right <= m.link.right, `${tag} the chip is inside of the link (${JSON.stringify(m.chip)})`);
      // Room above the first and below the last line of the text. Two empty
      // marks sit on these edges: the box of the text itself is rounded by the
      // browser, up to a pixel, in every chip.
      const room = (maxWidth) => page.evaluate((maxWidth) => {
        const chip = document.querySelector(".summary .similarlink .chip");
        if (!chip) return null;
        const mark = (edge) => {
          const m = document.createElement("span");
          m.style.cssText = `display: inline-block; width: 0; height: 0; vertical-align: ${edge}`;
          return m;
        };
        const first = mark("top");
        const last = mark("bottom");
        chip.style.maxWidth = maxWidth;
        chip.prepend(first);
        chip.append(last);
        const outer = chip.getBoundingClientRect();
        const m = { height: outer.height, top: first.getBoundingClientRect().top - outer.top, bottom: outer.bottom - last.getBoundingClientRect().bottom };
        first.remove();
        last.remove();
        chip.style.maxWidth = "";
        return m;
      }, maxWidth);
      const single = await room("");
      const wrapped = await room("9rem");
      check(!!single && Math.abs(single.top - single.bottom) <= 1, `${tag} the text is in the middle of the chip (${JSON.stringify(single)})`);
      check(!!wrapped && wrapped.height > single.height && Math.abs(wrapped.top - wrapped.bottom) <= 1, `${tag} also when it wraps (${JSON.stringify(wrapped)})`);
      await noScroll(tag);
      await shot(page, `similar-tag-${name}-${scheme}-${width}${js ? "" : "-nojs"}`);
      if (shots) await page.screenshot({ path: join(shots, `similar-tag-${name}-${scheme}-${width}${js ? "" : "-nojs"}-view.png`) });
      if (!(await click(page, ".similarlink", tag))) continue;
      // Without JavaScript in the page, evaluate still works: it is the browser's.
      const seen = await page.evaluate(() => {
        const r = document.getElementById("similar").getBoundingClientRect();
        const box = document.querySelector("#similar + div").getBoundingClientRect();
        const top = document.elementFromPoint(r.left + 5, r.top + r.height / 2);
        return { hash: location.hash, top: r.top, box: box.top, uncovered: top?.id === "similar" };
      });
      check(seen.hash === "#similar" && seen.top >= 0 && seen.box < floor && seen.uncovered, `${tag} the click leads to the box (${JSON.stringify(seen)})`);
    }
    const tag = `[similar-tag inbox ${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
    await page.goto(new URL("/", base).href, { waitUntil: "load" });
    const chips = await page.locator(".card.item .chip", { hasText: "similar before" }).allTextContents();
    check(chips.length === process.argv.slice(4).length, `${tag} every card has its chip (${JSON.stringify(chips)})`);
    await noScroll(tag);
    await shot(page, `similar-tag-inbox-${scheme}-${width}${js ? "" : "-nojs"}`);
    await ctx.close();
  }
}

// The Next decision button of the decision page: on an open decision (second
// button, after the form), on an answered one (primary, directly under the
// answer card), and at the end the empty state. Paths: an open decision, an
// answered one; the other open decisions are answered through the page.
async function displaySuite() {
  const variants = [];
  for (const js of [true, false]) for (const scheme of ["light", "dark"]) for (const width of [1280, 390]) variants.push([js, scheme, width]);
  for (const [js, scheme, width] of variants) {
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    const paths = process.argv.slice(4);
    for (const [i, path] of paths.entries()) {
      const tag = `[display ${path.split("/")[1] || "inbox"} ${i}, ${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
      await page.goto(new URL(path, base).href, { waitUntil: "load" });
      const read = () => page.evaluate(() => {
        const root = document.documentElement;
        const card = document.querySelector(".summary");
        const reason = document.querySelector(".reason");
        const text = document.querySelector(".reason-text");
        const cs = card && getComputedStyle(card);
        return {
          scroll: root.scrollWidth, client: root.clientWidth,
          content: cs && card.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
          reason: reason?.getBoundingClientRect().width,
          lines: text && text.clientHeight / parseFloat(getComputedStyle(text).lineHeight),
          cut: !!text && text.scrollHeight > text.clientHeight + 1,
        };
      });
      const m = await read();
      check(m.scroll <= m.client, `${tag} no sideways scrolling (${m.scroll} <= ${m.client})`);
      if (i < 2) await shot(page, `display-${path.split("/")[1]}-${scheme}-${width}${js ? "" : "-nojs"}`);
      if (path === "/") await shot(page, `display-inbox-${scheme}-${width}${js ? "" : "-nojs"}`);
      if (path === "/" || path === "/runs") continue;
      check(Math.abs(m.reason - m.content) <= 1, `${tag} the reason is as wide as the card (${m.reason}, ${m.content})`);
      const more = page.locator("details.reason-more > summary");
      if (path.startsWith("/approvals/")) {
        check(!m.cut && (await more.count()) === 0, `${tag} the whole reason is open`);
        continue;
      }
      const cancel = await page.locator('form[action$="/cancel"] button').boundingBox();
      check(!!cancel && cancel.height >= 44, `${tag} Cancel is at least 44 px high (${cancel?.height})`);
      check(m.lines <= 4.1, `${tag} at most four lines (${m.lines})`);
      const visible = (await more.count()) === 1 && (await more.isVisible());
      if (i === 1) check(m.cut && visible, `${tag} a long reason is cut and has Show more`);
      if (i === 3) check(!m.cut && (await more.count()) === 0, `${tag} a short reason has no button`);
      if (js) check(visible === m.cut, `${tag} Show more is there while something is cut (${visible}, ${m.cut})`);
      if (!visible) continue;
      check((await more.innerText()).trim() === "Show more", `${tag} the button says Show more`);
      await more.focus();
      await page.keyboard.press("Enter");
      const open = await read();
      check(!open.cut && (await more.innerText()).trim() === "Show less", `${tag} Show more shows the whole reason (${open.lines} lines)`);
      check(open.scroll <= open.client, `${tag} no sideways scrolling with the whole reason`);
      await more.click();
      check((await read()).lines <= 4.1, `${tag} Show less folds it again`);
    }
    await ctx.close();
  }
}

async function nextSuite() {
  for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
    const tag = `[next ${scheme}, ${width}px]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 } });
    const page = await ctx.newPage();
    const geometry = () => page.evaluate(() => {
      const a = [...document.querySelectorAll("main a.button")].find((e) => e.textContent.trim() === "Next decision");
      const r = a ? a.getBoundingClientRect() : null;
      const card = document.querySelector("section.card.answer");
      const c = card ? card.getBoundingClientRect() : null;
      const form = document.querySelector("form.answer-form");
      const f = form ? form.getBoundingClientRect() : null;
      return {
        scroll: document.documentElement.scrollWidth,
        inner: window.innerWidth,
        next: r ? { w: r.width, h: r.height, top: r.top + window.scrollY, primary: a.classList.contains("primary"), name: a.textContent.trim() } : null,
        cardBottom: c ? c.bottom + window.scrollY : null,
        formBottom: f ? f.bottom + window.scrollY : null,
      };
    });
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    let g = await geometry();
    check(g.scroll === g.inner, `${tag} open: no sideways scrolling (${g.scroll} vs ${g.inner})`);
    check(g.next !== null && !g.next.primary && g.next.top > g.formBottom, `${tag} open: a secondary Next decision button after the form (${JSON.stringify(g.next)}, form ends ${g.formBottom})`);
    check(g.next !== null && g.next.h >= 44 && g.next.w >= 44, `${tag} open: the button is at least 44 px (${g.next && Math.round(g.next.w)}x${g.next && Math.round(g.next.h)})`);
    await shot(page, `next-open-${scheme}-${width}`);
    await page.goto(new URL(nestedPath, base).href, { waitUntil: "load" });
    g = await geometry();
    check(g.scroll === g.inner, `${tag} answered: no sideways scrolling (${g.scroll} vs ${g.inner})`);
    check(g.next !== null && g.next.primary, `${tag} answered: a primary Next decision button (${JSON.stringify(g.next)})`);
    check(g.next !== null && g.next.h >= 44 && g.next.w >= 44, `${tag} answered: the button is at least 44 px (${g.next && Math.round(g.next.w)}x${g.next && Math.round(g.next.h)})`);
    check(g.next !== null && g.cardBottom !== null && g.next.top - g.cardBottom >= 0 && g.next.top - g.cardBottom <= 24, `${tag} answered: the button is at most 24 px under the answer card (${g.next && g.cardBottom !== null ? Math.round(g.next.top - g.cardBottom) : "?"} px)`);
    await shot(page, `next-answered-${scheme}-${width}`);
    await ctx.close();
  }
  // The option "After answering, go to the next open decision" at 390 px:
  // off by default, a labelled 44 px target above the answer buttons; on, the
  // answer jumps to the oldest open decision with the confirmation and the
  // box stays checked; off again, the answer stays on its own page.
  {
    const tag = "[auto jump, 390px]";
    const ctx = await newContext(browser, base, { colorScheme: "light", viewport: { width: 390, height: 844 } });
    const page = await ctx.newPage();
    await page.goto(new URL(suitePath, base).href, { waitUntil: "load" });
    const box = page.getByLabel("After answering, go to the next open decision");
    check((await box.count()) === 1 && !(await box.isChecked()), `${tag} one checkbox with its label, not checked by default`);
    const g = await page.evaluate(() => {
      const label = document.querySelector("form.answer-form label.check");
      const choice = document.querySelector(".choices button");
      const r = label.getBoundingClientRect();
      return { h: r.height, w: r.width, bottom: r.bottom, choiceTop: choice.getBoundingClientRect().top, vh: window.innerHeight, scroll: document.documentElement.scrollWidth, inner: window.innerWidth };
    });
    check(g.h >= 44 && g.w >= 44, `${tag} the label is at least 44 px (${Math.round(g.w)}x${Math.round(g.h)})`);
    check(g.bottom <= g.choiceTop && g.bottom < g.vh, `${tag} the box is above the answer buttons and on the first screen (bottom ${Math.round(g.bottom)}, buttons ${Math.round(g.choiceTop)}, screen ${g.vh})`);
    check(g.scroll === g.inner, `${tag} no sideways scrolling (${g.scroll} vs ${g.inner})`);
    await shot(page, "autonext-off-light-390");
    await box.check();
    await shot(page, "autonext-on-light-390");
    await page.locator(".choices button").first().click();
    await page.waitForLoadState("load");
    check(new URL(page.url()).pathname.startsWith("/decisions/") && new URL(page.url()).pathname !== suitePath, `${tag} the answer jumps to another decision (${new URL(page.url()).pathname})`);
    check(/^Done\s+Answered\.$/.test(await page.locator(".flash").innerText()), `${tag} the confirmation is shown on the target page`);
    check((await page.locator(".choices button").count()) > 0 && (await box.isChecked()), `${tag} the target is open and the box is still checked`);
    const target = new URL(page.url()).pathname;
    await box.uncheck();
    await page.locator(".choices button").first().click();
    await page.waitForLoadState("load");
    check(new URL(page.url()).pathname === target, `${tag} with the box off the answer stays on its own page (${new URL(page.url()).pathname})`);
    check((await page.locator(".answer-text").innerText()).startsWith("Answered:"), `${tag} the answered page confirms the answer`);
    await ctx.close();
  }
  // Answer every open decision through the pages; the last answered page has
  // the empty state and no button.
  const tag = "[next empty, 390px]";
  const ctx = await newContext(browser, base, { colorScheme: "light", viewport: { width: 390, height: 844 } });
  const page = await ctx.newPage();
  for (let i = 0; i < 10; i++) {
    await page.goto(new URL("/", base).href, { waitUntil: "load" });
    const card = page.locator('a.card.item[href^="/decisions/"]').first();
    if ((await card.count()) === 0) break;
    await card.click();
    await page.waitForLoadState("load");
    await page.locator(".choices button").first().click();
    await page.waitForLoadState("load");
  }
  check((await page.locator('a.card.item[href^="/decisions/"]').count()) === 0, `${tag} no open decision is left`);
  await page.goto(new URL(nestedPath, base).href, { waitUntil: "load" });
  const status = page.locator('p[role="status"]', { hasText: "No more open decisions." });
  check((await status.count()) === 1 && (await status.locator('a[href="/"]').innerText()) === "Inbox", `${tag} the empty state with a link to the inbox`);
  check((await page.locator("main a.button", { hasText: "Next decision" }).count()) === 0, `${tag} no Next decision button`);
  check(await page.evaluate(() => document.documentElement.scrollWidth === window.innerWidth), `${tag} no sideways scrolling`);
  await shot(page, "next-empty-light-390");
  await ctx.close();
}

// What the form of a decision looks like after a refused answer: the message is
// in view with the field that has the focus, the page has no accessibility
// problem and does not scroll sideways.
async function refusedChecks(page, tag, message, field) {
  // The browser gives the focus of autofocus when it draws the page, a moment after the load.
  await page.waitForSelector("form.answer-form :focus", { timeout: 5000 }).catch(() => {});
  const m = await page.evaluate(() => {
    const inView = (el) => { const r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= window.innerHeight; };
    const e = document.querySelector(".field-error");
    const f = document.activeElement;
    return {
      text: e ? e.textContent : null, seen: !!e && inView(e), id: e ? e.id : null, scrolled: window.scrollY,
      field: f.name, fieldSeen: inView(f), describedBy: f.getAttribute("aria-describedby"), invalid: f.getAttribute("aria-invalid"),
      wide: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  check(m.text === message, `${tag} the message is "${message}" (${m.text})`);
  check(m.seen && m.fieldSeen && m.scrolled > 0, `${tag} the message and the field are in view under a long document (${JSON.stringify(m)})`);
  check(m.field === field && m.describedBy === m.id && m.invalid === "true", `${tag} the focus is on the field "${field}" with the message (${m.field}, ${m.describedBy}, ${m.invalid})`);
  check(!m.wide, `${tag} no sideways scrolling after a refused answer`);
}

async function axeChecks(page, tag) {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
  check(results.violations.length === 0, `${tag} axe finds nothing (${results.violations.map((v) => `${v.id}: ${v.nodes[0].target}`).join(", ")})`);
}

// axe is a script itself, so it cannot check a context without JavaScript. This
// checks the same page, with the same cookies, while the scripts of approk are
// blocked: the page is then the one that a browser without JavaScript shows.
async function axeWithoutScripts(ctx, url, options, tag) {
  const bare = await browser.newContext(options);
  await bare.addCookies(await ctx.cookies());
  await bare.route("**/*.js", (route) => route.abort());
  const page = await bare.newPage();
  await page.goto(url, { waitUntil: "load" });
  await page.evaluate(() => { for (const d of document.querySelectorAll("details.code")) d.open = true; });
  await axeChecks(page, tag);
  await bare.close();
}

const commentIsFirst = (page) => page.evaluate(() => {
  const c = document.querySelector('form.answer-form [name="comment"]');
  const k = document.querySelector('form.answer-form [name="key"]');
  return !!c && !!k && !!(c.compareDocumentPosition(k) & Node.DOCUMENT_POSITION_FOLLOWING);
});

const rowColors = (page) => page.evaluate(() => [...document.querySelectorAll(".choices label.choice")].map((r) => getComputedStyle(r).backgroundColor));

// The grouped navigation: 390, 641, 768 and 1280 px, light and dark, with and
// without JavaScript, signed in as an administrator with the longest user name
// there is (suitePath). No sideways scrolling, targets of at least 44 px, axe
// with the menus closed and open, the Tab order, Enter, and Escape with the
// focus back on its button.
async function navSuite() {
  process.env.APPROK_UI_USER = suitePath;
  const entries = ["Inbox", "Actions", "Runs", "Decisions"];
  const system = ["Status", "Audit"];
  const name = (s) => s.replace(/\s*\d.*$/, "").trim();
  for (const scheme of ["light", "dark"]) {
    for (const width of [390, 641, 768, 1280]) {
      for (const js of [true, false]) {
        const tag = `[${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
        const narrow = width <= 640;
        const ctx = await newContext(browser, base, { colorScheme: scheme, javaScriptEnabled: js, viewport: { width, height: 800 } });
        const page = await ctx.newPage();
        await page.goto(base + "/status", { waitUntil: "load" });

        const fits = async (what) => {
          const w = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth]);
          check(w[0] <= w[1], `${tag} ${what}: no sideways scrolling (${w[0]} <= ${w[1]})`);
        };
        const targets = async (what) => {
          const small = await page.evaluate(() => [...document.querySelectorAll(".topbar nav a, .topbar nav button, .topbar .menu-toggle, .topbar .inbox-badge, .tabs a, .account button, .account input:not([type=hidden]):not([type=checkbox])")]
            .filter((el) => el.checkVisibility()).map((el) => [el.textContent.trim().slice(0, 20), el.getBoundingClientRect()])
            .filter(([, r]) => r.width < 43.5 || r.height < 43.5).map(([t, r]) => `${t} ${Math.round(r.width)}x${Math.round(r.height)}`));
          check(small.length === 0, `${tag} ${what}: targets are at least 44 px (${small.join(", ")})`);
        };
        const axe = async (what) => { if (js) await axeChecks(page, `${tag} ${what}:`); };
        const look = async (what) => { await fits(what); await targets(what); await axe(what); };
        const shown = () => page.evaluate(() => [...document.querySelectorAll('nav[aria-label="Main"] a, nav[aria-label="Main"] button')]
          .filter((el) => el.checkVisibility()).map((el) => el.textContent.trim()));
        const fromStart = () => page.evaluate(() => { document.body.tabIndex = -1; document.body.focus(); document.body.removeAttribute("tabindex"); });
        // The next n stops of the Tab key inside the navigation.
        const tabbed = async (n) => {
          const out = [];
          for (let i = 0; i < 12 + n && out.length < n; i++) {
            await page.keyboard.press("Tab");
            const t = await page.evaluate(() => document.activeElement.closest('nav[aria-label="Main"]') ? document.activeElement.textContent.trim() : null);
            if (t !== null) out.push(name(t));
          }
          return out;
        };
        const focused = () => page.evaluate(() => document.activeElement.getAttribute("aria-controls") ?? document.activeElement.id);
        const expanded = () => page.evaluate(() => [...document.querySelectorAll("[aria-expanded=true]")].map((b) => b.getAttribute("aria-controls")).join());

        await look("closed");
        await shot(page, `nav-${scheme}-${width}-${js ? "js" : "plain"}-closed`);
        const theme = `${scheme === "light" ? "Dark" : "Light"} theme`;
        const all = [...entries, ...system, "Account", "Admin", ...(js ? [theme] : []), "Sign out"];
        if (!js) {
          const got = (await shown()).map(name);
          check(got.join() === all.join(), `${tag} all groups are shown (${got.join(", ")})`);
          await fromStart();
          const order = await tabbed(all.length);
          check(order.join() === all.join(), `${tag} Tab order ${order.join(", ")}`);
        } else if (narrow) {
          check((await shown()).length === 0, `${tag} the menu is closed at first`);
          await headerEnd(page, tag);
          await page.focus("#menu-toggle");
          await page.keyboard.press("Enter");
          const got = (await shown()).map(name);
          check(got.join() === all.join(), `${tag} Enter opens one menu with all groups (${got.join(", ")})`);
          const order = await tabbed(all.length);
          check(order.join() === all.join(), `${tag} Tab order ${order.join(", ")}`);
          await look("open menu");
          await shot(page, `nav-${scheme}-${width}-open`);
          await page.click("#theme-toggle");
          check((await expanded()) === "site-menu", `${tag} switching the theme leaves the menu open`);
          await page.click("#theme-toggle");
          await page.keyboard.press("Escape");
          check((await expanded()) === "" && (await focused()) === "site-menu", `${tag} Escape closes the menu and gives its button the focus`);
        } else {
          const closed = (await shown()).map((t) => name(t));
          check(closed.slice(0, 5).join() === [...entries, "System"].join() && closed.length === 6, `${tag} closed: ${closed.join(", ")}`);
          await fromStart();
          const order = await tabbed(6);
          check(order.slice(0, 5).join() === [...entries, "System"].join(), `${tag} Tab order ${order.join(", ")}`);
          for (const [id, inside] of [["nav-system", system], ["nav-user", ["Account", "Admin", theme, "Sign out"]]]) {
            const button = `[aria-controls="${id}"]`;
            await page.focus(button);
            await page.keyboard.press("Enter");
            check((await expanded()) === id, `${tag} Enter opens ${id}`);
            const got = await tabbed(inside.length);
            check(got.join() === inside.join(), `${tag} Tab goes into ${id} (${got.join(", ")})`);
            await look(`open ${id}`);
            await shot(page, `nav-${scheme}-${width}-${id}`);
            await page.keyboard.press("Escape");
            check((await expanded()) === "" && (await focused()) === id, `${tag} Escape closes ${id} and gives its button the focus`);
          }
          await page.click('[aria-controls="nav-system"]');
          // The open panel may lie over the other button when the header wraps.
          await page.locator('[aria-controls="nav-user"]').dispatchEvent("click");
          check((await expanded()) === "nav-user", `${tag} at most one group is open (${await expanded()})`);
          await page.click("#theme-toggle");
          check((await expanded()) === "nav-user", `${tag} switching the theme leaves the group open`);
          await page.click("#theme-toggle");
          await page.mouse.click(5, 790);
          check((await expanded()) === "", `${tag} a click beside the group closes it`);
        }
        await page.goto(base + "/account", { waitUntil: "load" });
        await look("Account");
        await shot(page, `nav-${scheme}-${width}-${js ? "js" : "plain"}-account`);
        await page.goto(base + "/decisions", { waitUntil: "load" });
        await look("Decisions");
        await shot(page, `nav-${scheme}-${width}-${js ? "js" : "plain"}-decisions`);
        await ctx.close();
      }
    }
  }
}

// A decision that takes several answers: checkboxes in rows of at least 56 px
// that are tappable as a whole, the comment above the options as with one
// answer, nothing sent by Enter, and wrong input comes back filled in with the
// message in view. Paths: a decision with one answer, an open one with the
// longest labels under a long document (2 or 3 of 6), an answered one, and an
// open one to answer without JavaScript.
async function multipleSuite() {
  const [single, open, answered, plain] = process.argv.slice(4);
  for (const [scheme, width, height] of [["light", 1280, 800], ["dark", 1280, 800], ["light", 390, 844], ["dark", 390, 600]]) {
    const tag = `[${scheme}, ${width}x${height}]`;
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height } });
    const page = await ctx.newPage();
    await page.goto(new URL(single, base).href, { waitUntil: "load" });
    check(await commentIsFirst(page), `${tag} one answer: the comment field is before the first option`);
    await page.goto(new URL(open, base).href, { waitUntil: "load" });
    check(await commentIsFirst(page), `${tag} several answers: the comment field is before the first option`);
    const m = await page.evaluate(() => {
      const rows = [...document.querySelectorAll(".choices label.choice")];
      const rects = rows.map((r) => r.getBoundingClientRect());
      return {
        n: rows.length, heights: rects.map((r) => Math.round(r.height)), widths: rects.map((r) => Math.round(r.width)),
        checked: document.querySelectorAll('[name="key"]:checked').length, chips: rows.map((r) => !!r.querySelector(".chip")),
        main: Math.round(document.getElementById("main").getBoundingClientRect().width),
        wide: document.documentElement.scrollWidth > window.innerWidth, sent: Math.round(document.querySelector(".send button").getBoundingClientRect().height),
      };
    });
    check(m.n === 6 && m.checked === 0 && JSON.stringify(m.chips) === "[true,true,false,false,false,false]", `${tag} six options, the two recommended ones first, none ticked (${JSON.stringify(m)})`);
    check(m.heights.every((h) => h >= 56) && m.sent >= 56, `${tag} every row and the button are at least 56 px high (${m.heights}, ${m.sent})`);
    if (width < 500) check(m.widths.every((w) => w >= m.main - 40), `${tag} the rows use the full width (${m.widths} of ${m.main})`);
    check(!m.wide, `${tag} no sideways scrolling`);
    await axeChecks(page, `${tag} open:`);

    // A filled row is a ticked one, whether it is recommended (0 and 1) or not.
    await page.mouse.move(0, 0);
    const plainRows = await rowColors(page);
    check(plainRows.every((c) => c === plainRows[0]), `${tag} nothing ticked: a recommended row has the background of the others (${plainRows})`);
    for (const i of [0, 2]) await page.locator(".choices input").nth(i).check();
    await page.mouse.move(0, 0);
    const rowsNow = await rowColors(page);
    check(rowsNow[0] === rowsNow[2] && rowsNow[0] !== plainRows[0] && [1, 3, 4, 5].every((i) => rowsNow[i] === plainRows[0]), `${tag} only the two ticked rows are filled, both alike (${rowsNow})`);
    check((await page.locator(".choices .chip:visible").count()) === 2 && (await page.getByRole("checkbox", { name: /[^ ] Recommended$/ }).count()) === 2, `${tag} "Recommended" is visible and read once, ticked or not`);
    await axeChecks(page, `${tag} ticked:`);
    await shot(page, `multiple-ticked-${scheme}-${width}`);
    for (const i of [0, 2]) await page.locator(".choices input").nth(i).uncheck();

    // A tap at the far end of a row ticks it.
    const row = page.locator(".choices label.choice").nth(1);
    const box = await row.boundingBox();
    await row.click({ position: { x: box.width - 6, y: box.height - 6 } });
    check(await row.locator("input").isChecked(), `${tag} a tap at the edge of the row ticks it`);
    // Keyboard: Tab goes from row to row with a visible focus, Space ticks, Enter sends nothing.
    const posts = [];
    const onRequest = (rq) => { if (rq.method() !== "GET") posts.push(rq.url()); };
    page.on("request", onRequest);
    await page.locator('[name="comment"]').fill("kept text");
    await page.keyboard.press("Enter");
    await page.locator(".choices input").first().focus();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Space");
    await page.keyboard.press("Enter");
    await page.waitForTimeout(400);
    check(posts.length === 0, `${tag} Enter in the comment field or on a checkbox sends nothing (${posts})`);
    page.off("request", onRequest);
    const ring = await row.evaluate((el) => ({ width: parseFloat(getComputedStyle(el).outlineWidth), style: getComputedStyle(el).outlineStyle, on: el.contains(document.activeElement) }));
    check(ring.on && ring.style !== "none" && ring.width >= 2, `${tag} Tab reaches the next row and shows the focus around it (${JSON.stringify(ring)})`);
    check(!(await row.locator("input").isChecked()), `${tag} Space takes the tick away again`);
    await shot(page, `multiple-open-${scheme}-${width}`);

    // Too few: the form comes back as it was sent.
    await row.locator("input").check();
    await page.getByLabel("After answering, go to the next open decision").check();
    await page.getByRole("button", { name: "Send answer" }).click();
    await page.waitForSelector(".field-error");
    await refusedChecks(page, `${tag} too few:`, "Choose 2 to 3", "key");
    const kept = await page.evaluate(() => ({
      comment: document.querySelector('[name="comment"]').value, next: document.querySelector('[name="auto_next"]').checked,
      ticked: [...document.querySelectorAll(".choices label.choice")].map((r) => r.querySelector("input").checked),
    }));
    check(kept.comment === "kept text" && kept.next && JSON.stringify(kept.ticked) === "[false,true,false,false,false,false]", `${tag} the inputs are kept (${JSON.stringify(kept)})`);
    await axeChecks(page, `${tag} refused:`);
    await shot(page, `multiple-refused-${scheme}-${width}`);

    for (const [path, what] of [[answered, "answered"], ["/decisions", "list"]]) {
      await page.goto(new URL(path, base).href, { waitUntil: "load" });
      check(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${tag} ${what}: no sideways scrolling with six long keys`);
      await shot(page, `multiple-${what}-${scheme}-${width}`);
    }
    await ctx.close();
  }

  // Without JavaScript: the same way back, and then an answer.
  const tag = "[no JavaScript, 390px]";
  const ctx = await newContext(browser, base, { colorScheme: "light", viewport: { width: 390, height: 844 }, javaScriptEnabled: false });
  const page = await ctx.newPage();
  await page.goto(new URL(plain, base).href, { waitUntil: "load" });
  await page.locator('[name="comment"]').fill("kept text");
  await page.getByRole("button", { name: "Send answer" }).click();
  await refusedChecks(page, `${tag} nothing ticked:`, "Choose 2 to 3", "key");
  const rows = page.locator(".choices label.choice");
  await rows.nth(0).click();
  await rows.nth(2).click();
  await page.mouse.move(0, 0);
  const colors = await rowColors(page);
  check(colors[0] === colors[2] && colors[0] !== colors[1] && colors[1] === colors[3], `${tag} only the ticked rows are filled (${colors})`);
  await page.getByRole("button", { name: "Send answer" }).click();
  await page.waitForSelector(".answers");
  check((await page.locator(".answers li").count()) === 2 && (await page.locator(".comment-text").textContent()) === "kept text", `${tag} the answer has both options and the comment`);
  await ctx.close();
}

// A decision with allow_other. Paths: one with allow_comment false, then for
// each size and for the run without JavaScript two with one answer and one with
// several, all with the longest labels under a long document.
async function otherSuite() {
  const [silent, ...rest] = process.argv.slice(4);
  const url = (p) => new URL(p, base).href;
  const fields = (page) => page.locator('form.answer-form [name="comment"], form.answer-form textarea, form.answer-form input[type="text"]').count();
  const kept = (page) => page.evaluate(() => ({
    comment: document.querySelector('[name="comment"]').value, next: document.querySelector('[name="auto_next"]').checked,
    ticked: document.querySelectorAll('input[name="key"]:checked').length,
  }));
  const none = (page) => page.getByRole("button", { name: "None of these" });
  const missing = "Write what should happen instead.";
  const sizes = [["light", 1280, 800, true], ["dark", 1280, 800, true], ["light", 390, 844, true], ["dark", 390, 600, true], ["light", 390, 844, false]];
  for (const [i, [scheme, width, height, js]] of sizes.entries()) {
    const tag = `[${scheme}, ${width}x${height}${js ? "" : ", no JavaScript"}]`;
    const [option, own, multi] = rest.slice(3 * i, 3 * i + 3);
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    await page.goto(url(silent), { waitUntil: "load" });
    check((await fields(page)) === 0 && (await none(page).count()) === 0, `${tag} without comments there is no text field and no "None of these"`);

    // One answer.
    await page.goto(url(own), { waitUntil: "load" });
    check((await fields(page)) === 1 && await commentIsFirst(page), `${tag} one text field, before the first option`);
    const box = await none(page).boundingBox();
    const last = await page.locator("button.choice").last().boundingBox();
    check(box.height >= 56 && box.y >= last.y + last.height, `${tag} "None of these" is below the options and at least 56 px high (${JSON.stringify(box)})`);
    check(await none(page).evaluate((el) => !el.classList.contains("primary") && !el.classList.contains("recommended")), `${tag} "None of these" is neutral`);
    check(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), `${tag} no sideways scrolling`);
    if (js) await axeChecks(page, `${tag} one answer:`);
    // Keyboard: Enter makes a line in the text and does nothing on the checkbox.
    const posts = [];
    page.on("request", (rq) => { if (rq.method() !== "GET") posts.push(rq.url()); });
    await page.locator('[name="auto_next"]').focus();
    await page.keyboard.press("Space");
    await page.keyboard.press("Enter");
    await page.locator("textarea").focus();
    await page.keyboard.press("Enter");
    await page.waitForTimeout(400);
    check(posts.length === 0 && (await kept(page)).comment === "\n", `${tag} Enter sends nothing (${posts})`);
    await shot(page, `other-one-${scheme}-${width}${js ? "" : "-nojs"}`);
    await none(page).focus();
    await page.keyboard.press("Enter");
    await page.waitForSelector(".field-error");
    await refusedChecks(page, `${tag} no text:`, missing, "comment");
    check((await kept(page)).next, `${tag} the checkbox is kept`);
    if (js) await axeChecks(page, `${tag} no text:`);
    await shot(page, `other-one-refused-${scheme}-${width}${js ? "" : "-nojs"}`);
    // The focus is in the field: write, and send with the button.
    await page.locator('[name="auto_next"]').uncheck();
    await page.locator("textarea").focus();
    await page.keyboard.type("Neither,");
    await page.keyboard.press("Enter");
    await page.keyboard.type("wait until Monday");
    await none(page).click();
    await page.waitForSelector(".answer-text");
    const lines = await page.locator(".comment-text").evaluate((el) => ({ text: el.innerText, name: el.previousElementSibling.textContent }));
    check((await page.locator(".answer-text").innerText()) === "Answered: None of these" && lines.name === "Own answer" && lines.text === "Neither,\nwait until Monday", `${tag} the answer is shown with its lines (${JSON.stringify(lines)})`);
    if (js) await axeChecks(page, `${tag} answered:`);
    await shot(page, `other-answered-${scheme}-${width}${js ? "" : "-nojs"}`);

    // A tap on an option sends the text as its comment.
    await page.goto(url(option), { waitUntil: "load" });
    await page.locator("textarea").fill("but later");
    await page.locator("button.choice").nth(1).click();
    await page.waitForSelector(".answer-text");
    const c = await page.locator(".comment-text").evaluate((el) => `${el.previousElementSibling.textContent}: ${el.innerText}`);
    check(c === "Comment: but later" && !(await page.locator(".answer-text").innerText()).includes("None"), `${tag} an option with a text is an option with a comment (${c})`);

    // Several answers: ticks and "None of these" do not go together.
    await page.goto(url(multi), { waitUntil: "load" });
    check((await fields(page)) === 1 && await commentIsFirst(page), `${tag} several: one text field, before the first option`);
    const send = await page.getByRole("button", { name: "Send answer" }).boundingBox();
    const beside = await none(page).boundingBox();
    check(beside.height >= 56 && (width < 500 ? beside.y >= send.y + send.height : beside.y === send.y && beside.x >= send.x + send.width), `${tag} several: "None of these" is ${width < 500 ? "below" : "beside"} "Send answer" (${JSON.stringify([send, beside])})`);
    if (js) await axeChecks(page, `${tag} several:`);
    await shot(page, `other-several-${scheme}-${width}${js ? "" : "-nojs"}`);
    await none(page).click();
    await page.waitForSelector("#text-error");
    await refusedChecks(page, `${tag} several, no text:`, missing, "comment");
    await page.locator("textarea").fill("line 1\nline 2");
    await page.locator("label.choice").nth(0).click();
    await page.locator("label.choice").nth(3).click();
    await none(page).click();
    await page.waitForSelector("#choice-error");
    await refusedChecks(page, `${tag} several, ticks:`, "Untick the options, or send them with your comment.", "key");
    const k = await kept(page);
    check(k.comment === "line 1\nline 2" && k.ticked === 2 && !k.next, `${tag} several: the text and the ticks are kept (${JSON.stringify(k)})`);
    if (js) await axeChecks(page, `${tag} several, ticks:`);
    await shot(page, `other-several-refused-${scheme}-${width}${js ? "" : "-nojs"}`);
    await page.goto(url(multi), { waitUntil: "load" });
    check((await page.locator(".answer-form").count()) === 1, `${tag} several: nothing was stored`);
    await ctx.close();
  }
}

// The notice with the answers that can be taken back, at 390 px. Paths: an
// open decision with a long page, then the decisions to answer: 5 and 1 with
// JavaScript, 1 to take back, 5 and 1 without JavaScript.
async function undoSuite() {
  const [open, ...rest] = process.argv.slice(4);
  const url = (p) => new URL(p, base).href;
  // The place of every control of the page, and of the notice.
  const measure = (page) => page.evaluate(() => {
    const box = (el) => { const r = el.getBoundingClientRect(); return { top: r.top, bottom: r.bottom, left: r.left, width: r.width, height: r.height }; };
    const seen = (el) => { const r = el.getBoundingClientRect(); return r.width > 1 && r.height > 1 && getComputedStyle(el).visibility !== "hidden"; };
    const controls = [...document.querySelectorAll("header :is(a, button), main :is(a, button, input, textarea, summary)")].filter(seen);
    const bar = document.querySelector(".undo-bar");
    return {
      controls: controls.map((el) => ({ what: `${el.tagName} ${el.name || ""} ${(el.textContent || "").trim().slice(0, 20)}`, ...box(el) })),
      bar: bar && box(bar), rows: [...document.querySelectorAll(".undo-row")].map((el) => ({ over: getComputedStyle(el).visibility === "hidden", left: el.querySelector(".undo-left").textContent, ...box(el) })),
      buttons: [...document.querySelectorAll(".undo-row button")].map(box),
      inner: window.innerHeight, y: window.scrollY, end: window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1,
      wide: document.documentElement.scrollWidth > window.innerWidth, long: document.documentElement.scrollHeight > window.innerHeight,
    };
  });
  const toEnd = (page) => page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  const toTop = (page) => page.evaluate(() => window.scrollTo(0, 0));
  // The update banner of pwa.js, at the same place of the window.
  const banner = (page, on) => page.evaluate((show) => {
    document.getElementById("update-banner")?.remove();
    if (!show) return;
    const bar = document.createElement("div");
    bar.id = "update-banner";
    bar.className = "update-banner";
    bar.innerHTML = "<span>A new version of approk is available.</span><button type=button>Reload</button>";
    document.body.append(bar);
  }, on);
  // Whether a tap on the middle of every Undo button hits it, each scrolled
  // into view inside of the notice.
  const reachable = (page) => page.evaluate(() => [...document.querySelectorAll(".undo-row button")].every((b) => {
    b.scrollIntoView({ block: "nearest" });
    const r = b.getBoundingClientRect();
    return b.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
  }));
  const same = (a, b) => a.controls.length === b.controls.length && a.controls.every((c, i) => ["top", "bottom", "left", "width"].every((k) => Math.abs(c[k] - b.controls[i][k]) < 0.5));
  const answer = async (page, path) => {
    await page.goto(url(path), { waitUntil: "load" });
    await page.click("button.choice");
    await page.waitForLoadState("load");
  };

  for (const [scheme, height, js, offset] of [["light", 844, true, 0], ["dark", 600, false, 7]]) {
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width: 390, height }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    for (const [n, paths] of [[1, rest.slice(offset, offset + 1)], [5, rest.slice(offset + 1, offset + 6)]]) {
      const tag = `[${scheme}, 390x${height}${js ? "" : ", no JavaScript"}, ${n} answered]`;
      for (const p of paths) await answer(page, p);
      const own = await measure(page);
      check(own.rows.length === n, `${tag} the page after the answer has the notice (${own.rows.length} rows)`);
      await page.goto(url(open), { waitUntil: "load" });
      const top = await measure(page);
      check(top.long && Math.abs(top.bar.bottom - top.inner) < 1, `${tag} the notice is at the bottom of the window while the page goes on below`);
      check(top.bar.height <= top.inner * 0.4 + 1, `${tag} it takes at most 40% of the window (${Math.round(top.bar.height)} of ${top.inner} px)`);
      check(top.buttons.every((b) => b.width >= 44 && b.height >= 44), `${tag} Undo is at least 44x44 px (${top.buttons.map((b) => `${Math.round(b.width)}x${Math.round(b.height)}`).join(", ")})`);
      check(!top.wide, `${tag} the page does not scroll sideways`);
      if (js) await axeChecks(page, tag); // axe needs scripts
      await toTop(page);
      await banner(page, true);
      check(await reachable(page), `${tag} every Undo can be tapped, also with the update banner`);
      await toEnd(page);
      check(await reachable(page), `${tag} the same at the end of the page`);
      await banner(page, false);
      await toEnd(page);
      const end = await measure(page);
      const last = end.controls.reduce((a, b) => (b.bottom > a.bottom ? b : a));
      check(end.end && last.bottom <= end.bar.top && last.top >= 0, `${tag} at the end of the page the last control (${last.what}) is above the notice (${Math.round(last.bottom)} <= ${Math.round(end.bar.top)})`);
      await shot(page, `undo-${scheme}-${n}-${js ? "js" : "plain"}`);
      // A page that is shorter than the window.
      const list = await ctx.newPage();
      await list.goto(url("/decisions"), { waitUntil: "load" });
      await list.evaluate(() => { document.querySelector("main").replaceChildren(document.querySelector("h1")); });
      const short = await measure(list);
      check(!short.long && Math.abs(short.bar.bottom - short.inner) < 1, `${tag} on a short page the notice is at the bottom of the window`);
      await list.close();

      if (js) {
        check(end.rows.every((r) => !r.over && Number(r.left) >= 1 && Number(r.left) <= 20), `${tag} the rows count down (${end.rows.map((r) => r.left).join(", ")} s)`);
        await page.waitForFunction(() => [...document.querySelectorAll(".undo-row")].every((r) => getComputedStyle(r).visibility === "hidden"), null, { timeout: 30000 });
        const over = await measure(page);
        check(over.y === end.y && same(over, end), `${tag} at the end of the page nothing moves when the rows are over`);
        await toTop(page);
        const overTop = await measure(page);
        check(same(overTop, top), `${tag} nor at its top`);
        await banner(page, true);
        check(await page.evaluate(() => { const b = document.querySelector("#update-banner button"); const r = b.getBoundingClientRect(); return b.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)); }), `${tag} the update banner can be tapped when the rows are over`);
      } else {
        await page.waitForTimeout(21000);
        const over = await measure(page);
        check(over.rows.length === n && over.rows.every((r) => !r.over) && same(over, end), `${tag} the rows stay, nothing moves`);
        const [resp] = await Promise.all([page.waitForNavigation(), page.locator(".undo-row button").first().click()]);
        check(resp.status() === 409 && (await page.textContent("main")).includes("Too late. The answer has been sent."), `${tag} a late Undo says that it is too late (${resp.status()})`);
      }
    }
    if (js) {
      const tag = `[${scheme}, 390x${height}, taken back]`;
      await answer(page, rest[6]);
      await Promise.all([page.waitForNavigation(), page.click(".undo-row button")]);
      const text = await page.textContent("main");
      check(text.includes("Undone. Nothing was sent. Your answer was: "), `${tag} the page says so`);
      check((await page.locator("button.choice").count()) === 2 && (await page.locator(".undo-row").count()) === 0, `${tag} the decision can be answered again and the notice is gone`);
      await shot(page, `undo-${scheme}-done`);
      await axeChecks(page, tag);
    }
    await ctx.close();
  }
}

// The scripts of the four pages: their language, their colours, and the
// formatted version below the original, which the checkbox shows without a
// reload; without JavaScript a button does. Paths have ?page=approval, review,
// action or run.
async function codeViewSuite() {
  for (const js of [true, false]) for (const scheme of ["light", "dark"]) for (const width of [1280, 390]) {
    const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 }, javaScriptEnabled: js });
    const page = await ctx.newPage();
    const posts = [];
    page.on("request", (rq) => { if (rq.method() !== "GET") posts.push(new URL(rq.url()).pathname); });
    let loads = 0;
    page.on("load", () => loads++);
    const box = page.locator('#code-view input[name="formatted"]');
    const formatted = page.locator(".formatted");
    for (const path of process.argv.slice(4)) {
      const url = new URL(path, base);
      const name = url.searchParams.get("page");
      const tag = `[code-view ${name} ${scheme}, ${width}px${js ? "" : ", no JavaScript"}]`;
      const looks = async (what) => {
        const w = await page.evaluate(() => ({ scroll: document.documentElement.scrollWidth, client: document.documentElement.clientWidth }));
        check(w.scroll <= w.client, `${tag} ${what}: no sideways scrolling (${w.scroll} vs ${w.client})`);
        await (js ? axeChecks(page, `${tag} ${what}:`) : axeWithoutScripts(ctx, page.url(), { colorScheme: scheme, viewport: page.viewportSize() }, `${tag} ${what}:`));
        await shot(page, `code-view-${name}-${what}-${scheme}-${width}${js ? "" : "-nojs"}`);
      };
      const shown = async () => ({ n: await formatted.count(), visible: await formatted.evaluateAll((els) => els.filter((e) => e.checkVisibility()).length) });
      await page.goto(url.href, { waitUntil: "load" });
      // Every script open, so that everything below is about what is visible.
      await page.evaluate(() => { for (const d of document.querySelectorAll("details.code")) d.open = true; });

      const heads = await page.locator("details.code > summary", { hasText: /^Code/ }).allTextContents();
      check(heads.length === 3 && ["bash", "sh", "python"].every((l, i) => heads[i].startsWith(`Code · ${l} · `)), `${tag} the head of a script names its language (${JSON.stringify(heads)})`);
      const colors = await page.evaluate(() => {
        const pre = document.querySelector("details.code pre.code");
        return [...new Set([...pre.querySelectorAll("span")].map((s) => getComputedStyle(s).color)), getComputedStyle(pre).color];
      });
      check(new Set(colors).size >= 4, `${tag} the script is coloured (${colors})`);
      let s = await shown();
      check(s.n === 2 && s.visible === 0 && !(await box.isChecked()), `${tag} the formatted versions are off by default (${JSON.stringify(s)})`);
      const row = await page.locator("#code-view label.check").boundingBox();
      check(row.height >= 44, `${tag} the row of the checkbox is at least 44 px high (${row.height})`);
      check((await page.locator("#code-view button").isVisible()) === !js, `${tag} the button Apply is ${js ? "hidden" : "visible"}`);
      await looks("off");

      const fields = page.locator('[name="comment"][form="approve"], select[name^="cat_"], [name="backup"]');
      const values = () => fields.evaluateAll((els) => els.map((e) => `${e.name}=${e.type === "checkbox" ? e.checked : e.value}`));
      if (name === "approval") {
        await page.evaluate(() => { for (const d of document.querySelectorAll("details.info")) d.open = true; });
        await page.locator('[name="comment"][form="approve"]').fill("kept text");
        await page.locator('select[name^="cat_"]').first().selectOption("irreversible");
        await page.locator('[name="backup"]').uncheck();
      }
      const before = await values();
      check(name !== "approval" || (before.length === 5 && before.includes("backup=false") && before.includes("comment=kept text")), `${tag} the fields are filled in (${before})`);
      posts.length = 0;
      loads = 0;

      if (js) {
        const saved = () => page.waitForResponse((r) => new URL(r.url()).pathname === "/formatted");
        await box.focus();
        let answer = saved();
        await page.keyboard.press("Space");
        await answer;
        s = await shown();
        check(s.visible === 2 && loads === 0, `${tag} the checkbox shows the formatted versions without a reload (${JSON.stringify(s)}, ${loads} loads)`);
        await page.keyboard.press("Enter");
        await page.waitForTimeout(200);
        check(posts.join() === "/formatted" && loads === 0, `${tag} Enter on the checkbox sends nothing (${posts})`);
        check((await values()).join() === before.join(), `${tag} what was entered stays (${await values()})`);
        await looks("on");
        await page.reload({ waitUntil: "load" });
        check((await box.isChecked()) && (await page.locator(".formatted[hidden]").count()) === 0, `${tag} the choice is remembered`);
        answer = saved();
        await box.uncheck();
        await answer;
        check((await shown()).visible === 0, `${tag} the checkbox hides them again`);
      } else {
        // Enter sends the form of the checkbox, never the one that approves.
        await box.check();
        await box.focus();
        await Promise.all([page.waitForEvent("load"), page.keyboard.press("Enter")]);
        check(posts.join() === "/formatted", `${tag} Enter on the checkbox decides nothing (${posts})`);
        check(new URL(page.url()).pathname === url.pathname && (await box.isChecked()) && (await page.locator(".formatted[hidden]").count()) === 0, `${tag} back on the page with the formatted versions (${page.url()})`);
        await page.evaluate(() => { for (const d of document.querySelectorAll("details.code")) d.open = true; });
        check((await shown()).visible === 2, `${tag} they are visible`);
        await looks("on");
        await box.uncheck();
        await Promise.all([page.waitForEvent("load"), page.locator("#code-view button").click()]);
        check(!(await box.isChecked()) && (await page.locator(".formatted[hidden]").count()) === 2, `${tag} Apply turns them off again`);
      }
      if (name === "approval") check((await page.locator("button[form=approve]").count()) >= 2, `${tag} the request is still open`);
    }
    await ctx.close();
  }
}

if (suite === "lists") await listsSuite();
else if (suite === "theme") await themeSuite();
else if (suite === "inbox") await inboxSuite();
else if (suite === "next") await nextSuite();
else if (suite === "review-form") await reviewFormSuite();
else if (suite === "review-status") await reviewStatusSuite();
else if (suite === "similar-tag") await similarTagSuite();
else if (suite === "display") await displaySuite();
else if (suite === "multiple") await multipleSuite();
else if (suite === "other") await otherSuite();
else if (suite === "undo") await undoSuite();
else if (suite === "code-view") await codeViewSuite();
else if (suite === "status") await statusSuite();
else if (suite === "template") await templateSuite();
else if (suite === "decision") {
  await decisionSuite();
  await plainCssSuite();
}
else if (suite === "clients") await clientsSuite();
else if (suite === "nav") await navSuite();
else if (suite === "args") {
  await argsSuite();
  await nestedSuite();
}
else await usersSuite();
await browser.close();
console.log(failed === 0 ? `${suite}: ok` : `${suite}: ${failed} problem(s)`);
process.exit(failed === 0 ? 0 : 1);
