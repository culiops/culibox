"use strict";

// The per-tab answer cache between the terminal's link provider and
// POST /api/fs/resolve. A relative token (`app.js`, `docs/plan`) is a link only when
// the server finds a file for it, and the provider asks on every hover, so this is
// what keeps a line of non-file tokens (`v0.17.0`, `e.g.`) from costing a request
// per mouse move: a miss is remembered for 5 s, a hit for 30 s.
//
// Loaded as a classic script (after links.js, before terminal-tab.js). fsResolve
// lives in fsops.js, loaded later, so it is looked up when a request is made and
// not when this file runs.

const TERMRESOLVE_HIT_MS = 30000;
const TERMRESOLVE_MISS_MS = 5000;
// The server's limits (fsmention.go): 32 tokens of at most 512 bytes per request.
const TERMRESOLVE_MAX_TOKENS = 32;
const TERMRESOLVE_MAX_TOKEN_BYTES = 512;

class TermResolver {
  constructor({ fetchFn = (...a) => fsResolve(...a), now = Date.now, timeoutMs = 1500, max = 2000 } = {}) {
    this.fetchFn = fetchFn;
    this.now = now;
    this.timeoutMs = timeoutMs;
    this.max = max;
    this.base = null;
    this.cache = new Map(); // token -> { result, exp }, oldest first
    this.inflight = new Map(); // token -> Promise<{ ok, result }>
  }

  // sendable: a token the server would accept. Chunking keeps a request inside
  // the token count; this keeps one crafted line from failing a whole chunk.
  static sendable(token) {
    return token.length > 0 && token.length <= TERMRESOLVE_MAX_TOKEN_BYTES;
  }

  // call runs one request with the timeout. It resolves to the parsed answer and
  // rejects on any failure, including no answer in time (the request is aborted).
  async call(base, tokens, detail, timeoutMs) {
    const ctl = typeof AbortController === "function" ? new AbortController() : null;
    let timer;
    const late = new Promise((_, reject) => {
      timer = setTimeout(() => {
        if (ctl) ctl.abort();
        reject(new Error("resolve: no answer in " + timeoutMs + " ms"));
      }, timeoutMs);
    });
    try {
      return await Promise.race([Promise.resolve(this.fetchFn(base, tokens, detail, ctl && ctl.signal)), late]);
    } finally {
      clearTimeout(timer);
    }
  }

  // lookup answers `tokens` (relative path tokens, one `base`). `results` holds a
  // Result for every token it could answer, a miss as `{ candidates: [] }`; `ok` is
  // false when any token could not be answered, and then nothing of that request
  // was cached.
  async lookup(base, tokens) {
    if (base !== this.base) {
      this.base = base;
      this.cache.clear();
      this.inflight.clear();
    }
    const results = new Map();
    const waits = [];
    const toSend = [];
    const t = this.now();
    for (const tok of new Set(tokens)) {
      if (!TermResolver.sendable(tok)) continue;
      const c = this.cache.get(tok);
      if (c && c.exp > t) {
        results.set(tok, c.result);
        continue;
      }
      if (c) this.cache.delete(tok);
      const f = this.inflight.get(tok);
      if (f) waits.push([tok, f]);
      else toSend.push(tok);
    }
    for (let i = 0; i < toSend.length; i += TERMRESOLVE_MAX_TOKENS) {
      const chunk = toSend.slice(i, i + TERMRESOLVE_MAX_TOKENS);
      const p = this.request(base, chunk);
      for (const tok of chunk) {
        const own = p.then((m) => m.get(tok) || { ok: false });
        this.inflight.set(tok, own);
        waits.push([tok, own]);
      }
    }
    let ok = true;
    for (const [tok, p] of waits) {
      const a = await p;
      if (a.ok) results.set(tok, a.result);
      else ok = false;
    }
    return { ok, results };
  }

  // request sends one chunk and returns Map<token, { ok, result }>. It never
  // rejects. Its answer is cached only while `base` is still the tab's base: a late
  // answer for the checkout the agent just left must not serve the new one.
  async request(base, chunk) {
    const out = new Map();
    let ans;
    try {
      ans = await this.call(base, chunk, false, this.timeoutMs);
    } catch (_) {
      ans = null;
    }
    const live = this.base === base;
    const rows = ans && Array.isArray(ans.results) ? ans.results : null;
    if (!rows) {
      for (const tok of chunk) out.set(tok, { ok: false });
    } else {
      const byTok = new Map(rows.map((r) => [r.token, r]));
      const t = this.now();
      for (const tok of chunk) {
        const result = byTok.get(tok) || { token: tok, candidates: [], more: false, elsewhere: false };
        const hit = Array.isArray(result.candidates) && result.candidates.length > 0;
        out.set(tok, { ok: true, result });
        // A truncated answer may have stopped before it found the file.
        if (live && (hit || !ans.truncated)) this.store(tok, result, t + (hit ? TERMRESOLVE_HIT_MS : TERMRESOLVE_MISS_MS));
      }
    }
    if (live) for (const tok of chunk) this.inflight.delete(tok);
    return out;
  }

  store(tok, result, exp) {
    this.cache.delete(tok); // re-inserting makes it the newest
    this.cache.set(tok, { result, exp });
    while (this.cache.size > this.max) this.cache.delete(this.cache.keys().next().value);
  }

  // detail asks again for one token in detail mode (every candidate, the copies
  // that differ). Never cached. null when the server could not answer. The server
  // cuts a request at 1.5 s, so the client waits longer than that for it.
  async detail(base, token) {
    if (!TermResolver.sendable(token)) return null;
    try {
      const ans = await this.call(base, [token], true, this.timeoutMs * 2);
      const rows = ans && Array.isArray(ans.results) ? ans.results : [];
      return rows.find((r) => r.token === token) || rows[0] || null;
    } catch (_) {
      return null;
    }
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { TermResolver };
}
