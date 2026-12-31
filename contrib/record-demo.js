// Records the README demo (docs/assets/demo.gif and
// demo-decision.gif) as PNG frames from a
// running approk with demo data: a bot requests a run through the API, a
// human reviews and approves it in the web UI, and the run executes while
// its log appears live. Then a bot asks a question and the human answers it
// with one tap. contrib/record-demo.sh sets everything up and turns
// the frames into the GIF.
//
// Environment:
//   DEMO_URL           base URL of the running approk (default http://127.0.0.1:18195)
//   DEMO_TOKEN_FILE    file with the token of a client that may request DEMO_ACTION
//   DEMO_USER          approver user name
//   DEMO_PASSWORD_FILE file with the password of DEMO_USER
//   PLAYWRIGHT_MODULE  Playwright module to load (default: playwright)
//   CHROME             browser executable (default: Playwright's own Chromium)
//   DEMO_ACTION        action id the bot requests (default deploy-status-page)
//   DEMO_ACTION_TITLE  its title, used to find it in the inbox
//
// Usage: node contrib/record-demo.js <frames-dir>
const fs = require('fs');
const path = require('path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const U = process.env.DEMO_URL || 'http://127.0.0.1:18195';
const token = fs.readFileSync(process.env.DEMO_TOKEN_FILE, 'utf8').trim();
const user = process.env.DEMO_USER || 'Robin';
const password = fs.readFileSync(process.env.DEMO_PASSWORD_FILE, 'utf8').trim();
const actionID = process.env.DEMO_ACTION || 'deploy-status-page';
const actionTitle = process.env.DEMO_ACTION_TITLE || 'Deploy the status page';
const base = process.argv[2];
if (!base) {
  console.error('usage: node contrib/record-demo.js <frames-dir>');
  process.exit(2);
}
const FPS = 10;
let out;
function record(name) {
  out = path.join(base, name);
  fs.rmSync(out, { recursive: true, force: true });
  fs.mkdirSync(out, { recursive: true });
  n = 0;
}

let n = 0;
let page;
const mouse = { x: 1000, y: 660 };

async function decorate(caption) {
  await page.evaluate(({ caption, mouse }) => {
    let c = document.getElementById('demo-caption');
    if (!c) {
      c = document.createElement('div');
      c.id = 'demo-caption';
      c.style.cssText = 'position:fixed;right:24px;top:84px;z-index:99998;' +
        'background:rgba(20,30,24,.88);color:#fff;padding:9px 18px;border-radius:999px;' +
        'font:600 19px system-ui,sans-serif;box-shadow:0 4px 16px rgba(0,0,0,.25);white-space:nowrap';
      document.body.appendChild(c);
    }
    c.textContent = caption;
    let m = document.getElementById('demo-cursor');
    if (!m) {
      m = document.createElement('div');
      m.id = 'demo-cursor';
      m.style.cssText = 'position:fixed;width:22px;height:22px;z-index:99999;pointer-events:none;margin:-2px 0 0 -2px';
      m.innerHTML = '<svg viewBox="0 0 24 24" width="22" height="22"><path d="M4 2l16 9-7 2-3 7z" fill="#111" stroke="#fff" stroke-width="1.5" stroke-linejoin="round"/></svg>';
      document.body.appendChild(m);
      document.addEventListener('mousemove', (e) => {
        m.style.left = e.clientX + 'px';
        m.style.top = e.clientY + 'px';
      }, true);
    }
    m.style.left = mouse.x + 'px';
    m.style.top = mouse.y + 'px';
  }, { caption, mouse });
}

let captionText = '';
async function caption(text) {
  captionText = text;
  await decorate(text);
}
async function frame() {
  await decorate(captionText);
  await page.screenshot({ path: path.join(out, `f${String(n++).padStart(4, '0')}.png`) });
}
async function hold(seconds) {
  for (let i = 0; i < Math.round(seconds * FPS); i++) {
    const t = Date.now();
    await frame();
    const rest = 1000 / FPS - (Date.now() - t);
    if (rest > 0) await page.waitForTimeout(rest);
  }
}
async function moveTo(locator, steps = 24) {
  const box = await locator.boundingBox();
  const tx = box.x + box.width / 2;
  const ty = box.y + box.height / 2;
  const sx = mouse.x;
  const sy = mouse.y;
  for (let i = 1; i <= steps; i++) {
    const k = i / steps;
    const e = k < 0.5 ? 2 * k * k : 1 - Math.pow(-2 * k + 2, 2) / 2;
    mouse.x = sx + (tx - sx) * e;
    mouse.y = sy + (ty - sy) * e;
    await page.mouse.move(mouse.x, mouse.y);
    await frame();
  }
}
async function click() {
  await page.mouse.down();
  await frame();
  await page.mouse.up();
}

(async () => {
  const browser = await chromium.launch(process.env.CHROME ? { executablePath: process.env.CHROME } : {});
  const ctx = await browser.newContext({
    viewport: { width: 1100, height: 800 },
    deviceScaleFactor: 1,
    colorScheme: 'light',
  });
  page = await ctx.newPage();

  // Sign in as the approver (not recorded).
  await page.goto(U + '/login', { waitUntil: 'networkidle' });
  await page.fill('input[name=username]', user);
  await page.fill('input[name=password]', password);
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle' }), page.click('button[type=submit], button.primary')]);
  if (new URL(page.url()).pathname === '/login') throw new Error('sign-in failed');

  record('demo');
  // 1. The approver sees the empty inbox.
  await page.goto(U + '/', { waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('1 · The inbox is empty');
  await hold(2);

  // 2. A bot requests a run through the API.
  await caption('2 · A bot requests a run via the API');
  await hold(1);
  const res = await fetch(U + '/api/v1/actions/' + actionID + '/runs', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
    body: JSON.stringify({ reason: 'publish the updated status page' }),
  });
  const body = await res.json();
  if (body.state !== 'pending_approval') throw new Error('unexpected state ' + body.state);
  await page.waitForTimeout(1200);
  await page.reload({ waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('2 · A bot requests a run via the API');
  await hold(2.2);

  // 3. The approver opens the request and reviews the code.
  const item = page.locator('a.card.item', { hasText: actionTitle }).first();
  await moveTo(item);
  await hold(0.4);
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle' }), click()]);
  await page.mouse.move(mouse.x, mouse.y);
  await caption('3 · A human reviews the complete code');
  await hold(1.6);
  for (let i = 0; i < 14; i++) {
    await page.mouse.wheel(0, 80);
    await frame();
    await page.waitForTimeout(30);
  }
  await hold(1.4);

  // 4. The approver approves.
  const approve = page.getByRole('button', { name: 'Approve', exact: true });
  await approve.scrollIntoViewIfNeeded();
  await caption('4 · …and approves');
  await moveTo(approve);
  await hold(0.6);
  await Promise.all([page.waitForNavigation({ waitUntil: 'domcontentloaded' }), click()]);
  await page.waitForLoadState('networkidle');
  await page.mouse.move(mouse.x, mouse.y);

  // 5. The run executes and the log appears live.
  await caption('5 · The run executes, the log appears live');
  await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
  let done = false;
  for (let i = 0; i < 150 && !done; i++) {
    await frame();
    const text = await page.locator('body').innerText();
    done = i > 20 && /succeeded/.test(text);
    await page.waitForTimeout(1000 / FPS);
  }
  if (!done) throw new Error('the run did not succeed in time');

  // 6. The finished run with its complete log.
  await page.reload({ waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('6 · Done: the run succeeded');
  await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
  await hold(2.5);
  console.log(`frames: ${n}, run: ${body.run_id}`);

  // The second recording: a bot asks, the approver answers with one tap.
  record('demo-decision');
  await page.goto(U + '/', { waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('1 · Nothing waits for an answer');
  await hold(1.6);
  await caption('2 · A bot asks a question via the API');
  await hold(1);
  const asked = await fetch(U + '/api/v1/decisions', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
    body: JSON.stringify({
      question: 'When should the database upgrade run?',
      options: [
        { key: 'tonight', label: 'Tonight at 02:00', recommended: true },
        { key: 'weekend', label: 'On the weekend' },
        { key: 'now', label: 'Right now' },
      ],
      allow_other: true,
    }),
  });
  const decision = await asked.json();
  if (decision.state !== 'open') throw new Error('unexpected state ' + decision.state);
  await page.reload({ waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('2 · A bot asks a question via the API');
  await hold(2.2);
  await moveTo(page.locator('a.card.item', { hasText: 'database upgrade' }).first());
  await hold(0.4);
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle' }), click()]);
  await page.mouse.move(mouse.x, mouse.y);
  await caption('3 · A human picks an answer');
  await hold(2);
  await moveTo(page.locator('button[name=key][value=tonight]'));
  await hold(0.6);
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle' }), click()]);
  await page.mouse.move(mouse.x, mouse.y);
  await caption('4 · 10 seconds to undo');
  await hold(4);
  await page.waitForTimeout(7000);
  await page.reload({ waitUntil: 'networkidle' });
  await page.mouse.move(mouse.x, mouse.y);
  await caption('5 · Done: the bot gets the answer');
  await hold(2.5);
  console.log(`frames: ${n}, decision: ${decision.decision_id}`);
  await browser.close();
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
