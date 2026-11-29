"use strict";
// docslinks.js: links to the public docs, pinned to the build that is running (design DC24). A release build links to the tag it
// was made from (blob/v0.40.0/...); any other build (a dev build, a dirty tree, a bare commit, no answer yet) links to main.
// Classic script: loaded before steerrail.js, tierpick.js, copydialog.js and app.js, which call these as page globals.

const DOCS_REPO_URL = "https://github.com/culiops/culibox";

// docsRef: the git ref the docs are read at. The version string comes from /api/meta, so only a plain release tag (vX.Y.Z) goes
// into a URL; "v0.40.0-3-gabc1234", "v0.40.0-dirty", a bare sha, "" and anything else is main.
function docsRef(version) {
  return typeof version === "string" && /^v\d+\.\d+\.\d+$/.test(version) ? version : "main";
}

// docsUrl: the page for `path` (relative to the repo root) at the ref for `version`. A path ending in "/" is a folder (tree), any
// other a file (blob). An #anchor is kept.
function docsUrl(path, version) {
  const p = String(path || "");
  const hash = p.indexOf("#");
  const file = hash < 0 ? p : p.slice(0, hash);
  const anchor = hash < 0 ? "" : p.slice(hash);
  const dir = file.endsWith("/");
  return DOCS_REPO_URL + (dir ? "/tree/" : "/blob/") + docsRef(version) + "/" + (dir ? file.slice(0, -1) : file) + anchor;
}

// The running version, in memory only (nothing is stored). Set from /api/meta by the page's two meta readers.
let docsVersion = "";

// docsPaint: point every docs link in the page at the current version. A link is any <a data-docs-path>: the two static ones in
// index.html and each one docsLinkEl made. Cheap, and safe to call before the page has them.
function docsPaint() {
  if (typeof document === "undefined" || !document || typeof document.querySelectorAll !== "function") return;
  document.querySelectorAll("a[data-docs-path]").forEach((a) => {
    a.href = docsUrl(a.getAttribute("data-docs-path"), docsVersion);
  });
}

// docsSetVersion: the version /api/meta reported. Links already drawn follow it; a non-string is main.
function docsSetVersion(v) {
  const next = typeof v === "string" ? v : "";
  if (next === docsVersion) return;
  docsVersion = next;
  docsPaint();
}

// docsLinkEl: an <a> to `path` in a new tab, with no opener. `text` is text, never markup.
function docsLinkEl(text, path) {
  const a = document.createElement("a");
  a.className = "link docs-link";
  a.href = docsUrl(path, docsVersion);
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  a.setAttribute("data-docs-path", path);
  a.textContent = text;
  return a;
}

docsPaint(); // the two static links in index.html: main until the page knows the version

if (typeof module !== "undefined" && module.exports) {
  module.exports = { DOCS_REPO_URL, docsRef, docsUrl, docsSetVersion, docsLinkEl, docsPaint };
}
