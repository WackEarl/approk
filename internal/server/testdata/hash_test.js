"use strict";
// Runs the part of static/app.js that opens a closed <details> when it is the
// target of the address (#template on the run page) against a fake page.
// Usage: node hash_test.js <path to app.js>
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const src = fs.readFileSync(process.argv[2], "utf8");

function details() {
  return { tagName: "DETAILS", open: false, scrolled: 0, scrollIntoView() { this.scrolled++; } };
}

// page loads app.js on a page whose address has the given hash and whose
// elements are those of the map (by id).
function page(hash, elements) {
  const listeners = {};
  const doc = {
    hidden: false,
    getElementById: (id) => elements[id] || null,
    addEventListener() {},
    querySelectorAll: () => [],
    querySelector: () => null,
  };
  const location = { hash };
  const window = { addEventListener: (type, f) => { listeners[type] = f; } };
  vm.runInContext(src, vm.createContext({ document: doc, window, location, decodeURIComponent, setInterval() {}, Promise, Set, Date, isNaN }));
  return { location, listeners };
}

// Loaded with #template: the box is open and in view.
let box = details();
let p = page("#template", { template: box });
assert.equal(box.open, true);
assert.equal(box.scrolled, 1);

// No hash, or a hash for something else: the box stays closed.
box = details();
page("", { template: box });
page("#log", { template: box, log: { tagName: "H2" } });
assert.equal(box.open, false);
assert.equal(box.scrolled, 0);

// The hash changes on the page: the box opens then, once.
box = details();
p = page("#log", { template: box });
assert.equal(box.open, false);
p.location.hash = "#template";
p.listeners.hashchange();
assert.equal(box.open, true);
assert.equal(box.scrolled, 1);
p.listeners.hashchange();
assert.equal(box.scrolled, 1, "an open box is not scrolled to again");

// Only a <details> is opened: an element with an `open` property of its own is left alone.
const other = { tagName: "DIALOG", open: false, scrolled: 0, scrollIntoView() { this.scrolled++; } };
page("#template", { template: other });
assert.equal(other.open, false);
assert.equal(other.scrolled, 0);

// An unknown id, a bare #, and an address that cannot be decoded do nothing and do not throw.
for (const hash of ["#nothing-here", "#", "#%E0%A4%A", "#%"]) {
  box = details();
  p = page(hash, { template: box });
  p.listeners.hashchange();
  assert.equal(box.open, false, hash);
}

// An encoded id is decoded.
box = details();
page("#temp%6Cate", { template: box });
assert.equal(box.open, true);

console.log("ok");
