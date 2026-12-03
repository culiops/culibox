"use strict";
// Installable as an app on the phone (Task 13A): the web app manifest, its three icons and the two pages' <link>/<meta>.
// Read straight from static/ (no DOM needed). The Go test pins that the files are served before login.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f));
const text = (f) => read(f).toString("utf8");
const manifest = () => JSON.parse(text("manifest.webmanifest"));

const BG = "#0d0f12"; // kit.css :root --bg

test("manifest: the fields the founder picked, exact", () => {
  const m = manifest();
  assert.strictEqual(m.id, "/");
  assert.strictEqual(m.name, "CuliBox");
  assert.strictEqual(m.short_name, "CuliBox");
  assert.strictEqual(m.start_url, "/");
  assert.strictEqual(m.scope, "/");
  assert.strictEqual(m.display, "standalone");
  assert.strictEqual(m.background_color, BG);
  assert.strictEqual(m.theme_color, BG);
  assert.deepStrictEqual(m.icons, [
    { src: "/icon-192.png", sizes: "192x192", type: "image/png", purpose: "any" },
    { src: "/icon-512.png", sizes: "512x512", type: "image/png", purpose: "any" },
    { src: "/icon-maskable-512.png", sizes: "512x512", type: "image/png", purpose: "maskable" },
  ]);
});

test("manifest: kit.css --bg is the colour it names", () => {
  assert.match(text("kit.css"), /--bg:\s*#0d0f12\b/i);
});

test("manifest: no host, port or scheme anywhere (it must work on any origin)", () => {
  const raw = text("manifest.webmanifest");
  assert.doesNotMatch(raw, /https?:|\/\/|localhost|127\.0\.0\.1/i);
  const m = manifest();
  for (const p of [m.id, m.start_url, m.scope, ...m.icons.map((i) => i.src)]) assert.match(p, /^\/($|[^/])/, p);
});

function ihdr(file) {
  const b = read(file);
  assert.deepStrictEqual([...b.subarray(0, 8)], [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a], file + " is not a PNG");
  assert.strictEqual(b.subarray(12, 16).toString("latin1"), "IHDR");
  return [b.readUInt32BE(16), b.readUInt32BE(20), b.length];
}

test("icons: real PNGs of the declared size, small", () => {
  for (const [f, w, h] of [["icon-192.png", 192, 192], ["icon-512.png", 512, 512], ["icon-maskable-512.png", 512, 512]]) {
    const [gw, gh, len] = ihdr(f);
    assert.deepStrictEqual([gw, gh], [w, h], f);
    assert.ok(len < 60 * 1024, f + " is " + len + " bytes");
  }
});

test("pages: both link the manifest once, and theme-color is the manifest's", () => {
  const want = manifest().theme_color;
  for (const f of ["index.html", "login.html"]) {
    const html = text(f);
    // Task 1 added crossorigin="use-credentials" to both links; the count and theme-color checks stand.
    const links = html.match(/<link\s+rel="manifest"\s+href="\/manifest\.webmanifest"(\s+crossorigin="use-credentials")?\s*>/g) || [];
    assert.strictEqual(links.length, 1, f + " links the manifest " + links.length + " times");
    const metas = html.match(/<meta\s+name="theme-color"\s+content="([^"]*)"/g) || [];
    assert.strictEqual(metas.length, 1, f);
    assert.ok(metas[0].includes('content="' + want + '"'), f + ": " + metas[0]);
  }
});

// Task 1 (screen budget plan): Chromium sends no cookie with the manifest request unless the link says
// crossorigin="use-credentials", so an access proxy (Cloudflare Access) in front gets no session cookie for it.
test("both pages request the manifest with credentials (an access proxy in front needs its cookie)", () => {
  const want = '<link rel="manifest" href="/manifest.webmanifest" crossorigin="use-credentials">';
  for (const f of ["index.html", "login.html"]) {
    assert.ok(text(f).includes(want), f + " does not carry: " + want);
  }
});
