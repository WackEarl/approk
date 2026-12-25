// Signs a browser context in to approk through the sign-in endpoint, so the
// scripts reach the pages behind the login. The user comes from the
// environment (APPROK_UI_USER, APPROK_UI_PASSWORD), not the command line, so
// the password does not show up in a process list. Without APPROK_UI_USER the
// context stays signed out (the sign-in page itself).

// newContext opens a browser context with the given options and, when
// APPROK_UI_USER is set, a session cookie of that user.
export async function newContext(browser, base, options) {
  const context = await browser.newContext(options);
  // APPROK_UI_COOKIE=name=value adds one more cookie (a stored setting).
  const extra = process.env.APPROK_UI_COOKIE;
  if (extra && extra.includes("=")) {
    const [name, ...value] = extra.split("=");
    await context.addCookies([{ name, value: value.join("="), url: base }]);
  }
  const username = process.env.APPROK_UI_USER;
  if (!username) return context;
  // context.request shares the cookies of the context.
  const res = await context.request.post(new URL("/api/v1/auth/login", base).href, {
    data: { username, password: process.env.APPROK_UI_PASSWORD ?? "" },
  });
  if (!res.ok()) {
    throw new Error(`sign-in as ${username} failed: HTTP ${res.status()}`);
  }
  return context;
}
