// Fills a temporary approk with demo data and takes the README screenshots,
// each light and dark. contrib/make-screenshots.sh sets everything up.
//
// Environment: DEMO_URL, DEMO_USER, DEMO_PASSWORD_FILE, DEMO_TOKEN_FILE (bot
// atlas), DEMO_SECOND_TOKEN_FILE (bot nova), PLAYWRIGHT_MODULE, CHROME.
//
// Usage: node contrib/make-screenshots.js <output-dir>
const fs = require('fs');
const path = require('path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const U = process.env.DEMO_URL;
const read = (name) => fs.readFileSync(process.env[name], 'utf8').trim();
const atlas = read('DEMO_TOKEN_FILE');
const nova = read('DEMO_SECOND_TOKEN_FILE');
const out = process.argv[2];
if (!U || !out) {
  console.error('usage: contrib/make-screenshots.sh [output-directory]');
  process.exit(2);
}

const desktop = { width: 1280, height: 800 };
const phone = { width: 390, height: 844 };

async function api(token, url, body) {
  const res = await fetch(U + url, {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new Error(url + ': ' + res.status + ' ' + (await res.text()));
  return res.json();
}
const run = (token, action, reason, params) =>
  api(token, '/api/v1/actions/' + action + '/runs', { reason, params });
const ask = (token, question, labels, extra) =>
  api(token, '/api/v1/decisions', {
    question,
    options: labels.map((label, i) => ({ key: 'o' + i, label, recommended: i === 0 })),
    ...extra,
  });

(async () => {
  const browser = await chromium.launch(process.env.CHROME ? { executablePath: process.env.CHROME } : {});
  const ctx = await browser.newContext({ viewport: desktop });
  const page = await ctx.newPage();
  await page.goto(U + '/login', { waitUntil: 'networkidle' });
  await page.fill('input[name=username]', process.env.DEMO_USER);
  await page.fill('input[name=password]', read('DEMO_PASSWORD_FILE'));
  await Promise.all([page.waitForNavigation({ waitUntil: 'networkidle' }), page.click('button[type=submit], button.primary')]);
  if (new URL(page.url()).pathname === '/login') throw new Error('sign-in failed');

  async function click(url, button) {
    await page.goto(url, { waitUntil: 'networkidle' });
    await Promise.all([
      page.waitForNavigation({ waitUntil: 'networkidle' }),
      page.getByRole('button', { name: button, exact: true }).click(),
    ]);
  }

  // History: finished and denied runs, answered decisions.
  const approve = [
    [atlas, 'deploy-status-page', 'publish the incident report'],
    [nova, 'set-log-level', 'debug a failing job on app.example.com', { log_level: 'debug' }],
    [nova, 'set-log-level', 'the job is fixed, back to normal', { log_level: 'info' }],
  ];
  for (const [token, action, reason, params] of approve) {
    const r = await run(token, action, reason, params);
    await click(r.approval_url, 'Approve');
  }
  const denied = await run(atlas, 'deploy-status-page', 'publish an unfinished draft');
  await click(denied.approval_url, 'Deny');
  for (const [token, question, labels] of [
    [nova, 'Keep the old backups of db.example.com?', ['Keep 30 days', 'Delete now']],
    [atlas, 'Which title should the release post have?', ['Faster status page', 'A new status page']],
  ]) {
    const d = await ask(token, question, labels);
    await page.goto(U + '/decisions/' + d.decision_id, { waitUntil: 'networkidle' });
    await Promise.all([
      page.waitForNavigation({ waitUntil: 'networkidle' }),
      page.locator('button[name=key]').first().click(),
    ]);
  }
  // Wait until the answers can no longer be undone.
  await page.waitForTimeout(11000);

  // Open requests.
  const decision = await ask(
    atlas,
    'When should the database upgrade run?',
    ['Tonight at 02:00', 'On the weekend', 'Right now'],
    { allow_other: true },
  );
  await ask(nova, 'Send the weekly report to the whole team?', ['Yes, to everyone', 'Only to the leads']);
  await run(nova, 'set-log-level', 'collect details about slow requests', { log_level: 'debug' });
  const pending = await run(atlas, 'deploy-status-page', 'publish the updated status page');

  const shots = [
    ['approval-phone', phone, pending.approval_url.replace(U, '')],
    ['decision-phone', phone, '/decisions/' + decision.decision_id],
    ['inbox', desktop, '/'],
    ['decisions', desktop, '/decisions'],
    ['runs', desktop, '/runs'],
    ['action-set-log-level', desktop, '/actions/set-log-level'],
  ];
  const state = await ctx.storageState();
  for (const scheme of ['light', 'dark']) {
    for (const [name, viewport, url] of shots) {
      const c = await browser.newContext({ viewport, deviceScaleFactor: 2, colorScheme: scheme, storageState: state });
      const p = await c.newPage();
      await p.goto(U + url, { waitUntil: 'networkidle' });
      await p.evaluate(() => document.fonts.ready);
      await p.screenshot({ path: path.join(out, name + (scheme === 'dark' ? '-dark' : '') + '.png') });
      await c.close();
    }
  }
  await browser.close();
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
