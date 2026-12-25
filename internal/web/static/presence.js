"use strict";

// "Somebody uses CuliBox": while a person types, clicks or taps in this page, the server hears it, at most once a minute, and sends nothing to
// their phone (internal/channel, "away"). A key in a terminal counts: the listeners are in the capture phase, before xterm takes the event.
//
// Only what a person did counts (isTrusted), never an event a script made. The answer does not matter: a server without channels says 404 and
// a page that is signed out 401, and neither is this file's to say. It does not go through app.js's api for that reason.
//
// Classic script: every top-level name starts with pres/PRES_.

const PRES_EVERY_MS = 60000;

// presMake(send, now): the listener. `send` is called at the first touch and then at most once in PRES_EVERY_MS.
function presMake(send, now) {
  let last = -Infinity;
  return (e) => {
    if (!e || e.isTrusted !== true) return;
    const t = now();
    // A clock that was set back must not silence it.
    if (t >= last && t - last < PRES_EVERY_MS) return;
    last = t;
    send();
  };
}

function presSend() {
  try {
    fetch("/api/presence", { method: "POST", credentials: "same-origin", keepalive: true }).catch(() => {});
  } catch (_) { /* the next touch tries again in a minute */ }
}

function presStart(doc) {
  const on = presMake(presSend, () => Date.now());
  for (const type of ["keydown", "pointerdown", "touchstart"]) doc.addEventListener(type, on, { capture: true, passive: true });
}

if (typeof document !== "undefined") presStart(document);

if (typeof module !== "undefined" && module.exports) {
  module.exports = { PRES_EVERY_MS, presMake, presStart };
}
