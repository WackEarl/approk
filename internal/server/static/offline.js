"use strict";
// The offline page tries again by itself when the device comes back online.
// The link on the page does the same by hand and works without JavaScript.
window.addEventListener("online", () => window.location.reload());
