// Browser check of the images in a document (#586): the page of a decision with a single picture and a before/after table,
// the document page, the full-screen viewer (counter, Previous/Next, Escape and focus, Actual size), 44 px buttons, no
// sideways scrolling, axe on the page and on the open viewer, the page without JavaScript, and no errors in the console
// (a violation of the Content-Security-Policy shows up there). Called by TestDecisionImagesBrowser:
//   node images.mjs <base url> <decision path> <document path> <decision path with a long text only>
// Needs APPROK_UI_USER and APPROK_UI_PASSWORD. Screenshots go to APPROK_UI_SHOTS when set.
import { chromium } from "playwright";
import AxeBuilder from "@axe-core/playwright";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { newContext } from "./signin.mjs";

const [base, decisionPath, documentPath, textPath] = process.argv.slice(2);
if (!base || !decisionPath || !documentPath || !textPath || !process.env.APPROK_UI_USER) {
  console.error("usage: node images.mjs <base url> <decision path> <document path> <text decision path> (with APPROK_UI_USER and APPROK_UI_PASSWORD)");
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
async function axe(page, tag, what) {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical" || v.id === "heading-order");
  for (const v of bad) {
    console.log(`       ${v.id} (${v.impact}): ${v.help}`);
    for (const n of v.nodes.slice(0, 3)) console.log(`         ${n.target.join(" ")}`);
  }
  check(bad.length === 0, `${tag} axe: no violations on ${what}`);
}

const browser = await chromium.launch({ channel: process.env.APPROK_AXE_CHANNEL || undefined });

async function pageChecks(page, tag, path) {
  await page.goto(new URL(path, base).href, { waitUntil: "load" });
  await page.waitForFunction(() => [...document.images].every((i) => i.complete));
  const m = await page.evaluate(() => {
    const table = document.querySelector("table.compare");
    const tr = table ? table.getBoundingClientRect() : null;
    const cells = table ? [...table.querySelectorAll("tbody td")] : [];
    const pics = [...document.querySelectorAll(".doc a.doc-img img")];
    return {
      links: document.querySelectorAll(".doc a.doc-img").length,
      caps: [...document.querySelectorAll(".doc .doc-cap")].map((c) => c.textContent),
      alts: pics.map((p) => p.getAttribute("alt")),
      cols: table ? table.querySelectorAll("thead th").length : 0,
      tableWidth: tr ? tr.width : 0,
      cellWidths: cells.map((c) => c.getBoundingClientRect().width),
      inCells: table ? [...table.querySelectorAll("img")].every((i) => {
        const r = i.getBoundingClientRect();
        return r.width > 20 && r.left >= tr.left - 1 && r.right <= tr.right + 1 && i.naturalWidth > 0;
      }) : false,
      scroll: document.documentElement.scrollWidth,
      inner: window.innerWidth,
      noTableScroll: table ? table.scrollWidth <= table.clientWidth + 1 : false,
    };
  });
  check(m.links === 3, `${tag} ${path}: three pictures, each a link (${m.links})`);
  check(m.alts.every((a) => a && a.length > 0) && m.caps.length === 3 && m.caps.every((c, i) => c === m.alts[i]), `${tag} every picture has alt text and the same text as caption (${m.alts})`);
  check(m.cols === 2 && m.cellWidths.length === 2, `${tag} the comparison has two columns (${m.cols})`);
  check(m.cellWidths.every((w) => w <= m.tableWidth / 2 + 1), `${tag} each column is at most half of the table (${m.cellWidths.map(Math.round)} of ${Math.round(m.tableWidth)})`);
  check(m.inCells && m.noTableScroll, `${tag} the pictures of the comparison are fully inside it`);
  check(m.scroll <= m.inner, `${tag} ${path}: no sideways scrolling (${m.scroll} > ${m.inner})`);
  if (path === decisionPath) {
    // The preview of a document with pictures is not a scroll box: no picture is cut off.
    const box = await page.evaluate(() => {
      const d = document.querySelector(".docpreview .doc");
      const cs = getComputedStyle(d), dr = d.getBoundingClientRect();
      const imgs = [...d.querySelectorAll("img")].map((i) => i.getBoundingClientRect());
      return { maxHeight: cs.maxHeight, overflowY: cs.overflowY, scrolls: d.scrollHeight > d.clientHeight + 1, cut: imgs.some((r) => r.bottom > dr.bottom + 1), imgs: imgs.length };
    });
    check(box.maxHeight === "none" && box.overflowY === "visible" && !box.scrolls && !box.cut && box.imgs === 3, `${tag} the preview shows all pictures in full (max-height ${box.maxHeight}, overflow ${box.overflowY}, scrolls ${box.scrolls}, cut ${box.cut})`);
  }
}

// A long text document keeps its scroll box.
async function textChecks(page, tag) {
  await page.goto(new URL(textPath, base).href, { waitUntil: "load" });
  const box = await page.evaluate(() => {
    const d = document.querySelector(".docpreview .doc");
    const cs = getComputedStyle(d);
    return { maxHeight: parseFloat(cs.maxHeight), overflowY: cs.overflowY, scrolls: d.scrollHeight > d.clientHeight + 1, height: d.getBoundingClientRect().height, rem: parseFloat(getComputedStyle(document.documentElement).fontSize) };
  });
  check(box.maxHeight === 28 * box.rem && box.overflowY === "auto" && box.scrolls && box.height <= box.maxHeight + 1, `${tag} a text-only preview keeps its scroll box (max-height ${box.maxHeight}, overflow ${box.overflowY}, scrolls ${box.scrolls}, height ${Math.round(box.height)})`);
  await shot(page, `images-textonly-${tag.replace(/[^a-z0-9]+/gi, "-")}`);
}

async function viewerChecks(page, tag) {
  const errors = [];
  page.on("console", (msg) => { if (msg.type() === "error" || msg.type() === "warning") errors.push(msg.text()); });
  page.on("pageerror", (err) => errors.push(String(err)));

  await page.goto(new URL(decisionPath, base).href, { waitUntil: "load" });
  await page.waitForFunction(() => [...document.images].every((i) => i.complete));
  const firstAlt = await page.locator(".doc a.doc-img img").first().getAttribute("alt");
  await page.locator(".doc a.doc-img").first().click();
  const dlg = page.locator("dialog.lightbox[open]");
  check((await dlg.count()) === 1, `${tag} a tap on the picture opens the viewer`);
  check((await page.locator(".lb-cap").innerText()) === firstAlt, `${tag} the viewer shows the alt text (${firstAlt})`);
  check((await page.locator(".lb-count").innerText()) === "1 / 3", `${tag} the counter says 1 / 3`);
  check(await page.evaluate(() => document.activeElement && document.activeElement.closest("dialog.lightbox") !== null), `${tag} the focus is inside the viewer`);
  const sizes = await page.evaluate(() => [...document.querySelectorAll("dialog.lightbox button")].filter((b) => b.getBoundingClientRect().width > 0).map((b) => [b.textContent, b.getBoundingClientRect().width, b.getBoundingClientRect().height]));
  check(sizes.length === 4 && sizes.every(([, w, h]) => w >= 44 && h >= 44), `${tag} four buttons, each at least 44 x 44 px (${sizes.map(([t, w, h]) => `${t} ${Math.round(w)}x${Math.round(h)}`).join(", ")})`);
  const touch = await page.evaluate(() => getComputedStyle(document.querySelector(".lb-stage")).touchAction);
  // Chrome reports pan-x pan-y pinch-zoom as "manipulation"; both and "auto" keep pinch zoom.
  check(touch.includes("pinch-zoom") || touch === "manipulation" || touch === "auto", `${tag} the viewer allows pinch zoom (touch-action: ${touch})`);
  await shot(page, `images-viewer-${tag.replace(/[^a-z0-9]+/gi, "-")}`);
  await axe(page, tag, "the open viewer");

  await page.locator(".lb-next").click();
  check((await page.locator(".lb-count").innerText()) === "2 / 3", `${tag} Next shows 2 / 3`);
  await page.keyboard.press("ArrowRight");
  check((await page.locator(".lb-count").innerText()) === "3 / 3", `${tag} the arrow key right shows 3 / 3`);
  await page.keyboard.press("ArrowRight");
  check((await page.locator(".lb-count").innerText()) === "1 / 3", `${tag} it wraps around to 1 / 3`);
  await page.keyboard.press("ArrowLeft");
  check((await page.locator(".lb-count").innerText()) === "3 / 3", `${tag} the arrow key left goes back to 3 / 3`);
  await page.locator(".lb-prev").click();
  check((await page.locator(".lb-count").innerText()) === "2 / 3", `${tag} Previous shows 2 / 3`);
  const thirdAlt = await page.evaluate(() => document.querySelector(".lb-stage img").getAttribute("alt"));
  const secondAlt = await page.locator(".doc a.doc-img img").nth(1).getAttribute("alt");
  check(thirdAlt === secondAlt, `${tag} the picture of 2 / 3 is the second one of the page (${thirdAlt})`);

  // Actual size: the picture at its own size, the viewer scrolls both ways.
  await page.locator(".lb-actual").click();
  const a = await page.evaluate(() => {
    const s = document.querySelector(".lb-stage"), i = s.querySelector("img");
    return { pressed: document.querySelector(".lb-actual").getAttribute("aria-pressed"), natural: i.naturalWidth, shown: i.clientWidth, sx: s.scrollWidth > s.clientWidth, sy: s.scrollHeight > s.clientHeight };
  });
  check(a.pressed === "true" && a.natural > 0 && a.natural === a.shown, `${tag} Actual size: the picture is shown at ${a.natural} px (${a.shown}), pressed ${a.pressed}`);
  check(a.sx && a.sy, `${tag} Actual size: the viewer scrolls sideways and down (${a.sx}, ${a.sy})`);
  await shot(page, `images-actual-${tag.replace(/[^a-z0-9]+/gi, "-")}`);
  await page.locator(".lb-actual").click();
  const f = await page.evaluate(() => {
    const s = document.querySelector(".lb-stage"), i = s.querySelector("img");
    return { fit: i.clientWidth <= s.clientWidth && i.clientHeight <= s.clientHeight, pressed: document.querySelector(".lb-actual").getAttribute("aria-pressed") };
  });
  check(f.fit && f.pressed === "false", `${tag} a second tap fits the picture to the screen again`);

  await page.keyboard.press("Escape");
  check((await page.locator("dialog.lightbox[open]").count()) === 0, `${tag} Escape closes the viewer`);
  // The close event is a task of its own: wait for what it does.
  await page.waitForFunction(() => !document.documentElement.classList.contains("lb-open"));
  const back = await page.evaluate(() => {
    const el = document.activeElement;
    return { onPicture: !!el && el.classList.contains("doc-img"), index: [...document.querySelectorAll(".doc a.doc-img")].indexOf(el) };
  });
  check(back.onPicture && back.index === 1, `${tag} the focus is back on the picture that was shown (index ${back.index})`);
  check(await page.evaluate(() => !document.documentElement.classList.contains("lb-open")), `${tag} the page scrolls again`);
  // The Close button too.
  await page.locator(".doc a.doc-img").nth(2).click();
  check((await page.locator(".lb-count").innerText()) === "3 / 3", `${tag} the third picture opens at 3 / 3`);
  await page.locator(".lb-close").click();
  check((await page.locator("dialog.lightbox[open]").count()) === 0, `${tag} Close closes the viewer`);
  // A modified click keeps its normal meaning (a new tab).
  const popups = [];
  page.context().on("page", (p) => popups.push(p));
  await page.locator(".doc a.doc-img").first().click({ modifiers: ["Control"] });
  await page.waitForTimeout(300);
  check((await page.locator("dialog.lightbox[open]").count()) === 0, `${tag} a Ctrl-click does not open the viewer`);
  for (const p of popups) await p.close();
  await axe(page, tag, "the page");
  check(errors.length === 0, `${tag} no console errors or CSP violations (${errors.slice(0, 3).join(" | ")})`);
}

for (const [scheme, width] of [["light", 1280], ["dark", 1280], ["light", 390], ["dark", 390]]) {
  const tag = `[${scheme}, ${width}px]`;
  const ctx = await newContext(browser, base, { colorScheme: scheme, viewport: { width, height: width < 500 ? 844 : 800 }, hasTouch: width < 500, isMobile: width < 500 });
  const page = await ctx.newPage();
  await pageChecks(page, tag, decisionPath);
  await shot(page, `images-decision-${scheme}-${width}`);
  await pageChecks(page, tag, documentPath);
  await shot(page, `images-document-${scheme}-${width}`);
  await textChecks(page, tag);
  await viewerChecks(page, tag);
  await ctx.close();
}

// Without JavaScript the tap on a picture leads to the image file.
{
  const tag = "[no JavaScript]";
  const ctx = await newContext(browser, base, { viewport: { width: 390, height: 844 }, javaScriptEnabled: false });
  const page = await ctx.newPage();
  await page.goto(new URL(decisionPath, base).href, { waitUntil: "load" });
  check((await page.locator("dialog").count()) === 0 && (await page.locator(".doc a.doc-img").count()) === 3, `${tag} the pictures are links, there is no viewer`);
  const href = await page.locator(".doc a.doc-img").first().getAttribute("href");
  const [resp] = await Promise.all([page.waitForNavigation(), page.locator(".doc a.doc-img").first().click()]);
  check(resp !== null && new URL(page.url()).pathname === href, `${tag} a tap leads to the image file (${new URL(page.url()).pathname})`);
  check((await resp.headerValue("content-type")) === "image/png", `${tag} it is served as an image (${await resp.headerValue("content-type")})`);
  await ctx.close();
}

await browser.close();
console.log(failed === 0 ? "images: ok" : `images: ${failed} problem(s)`);
process.exit(failed === 0 ? 0 : 1);
