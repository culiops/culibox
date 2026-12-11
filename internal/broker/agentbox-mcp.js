#!/usr/bin/env node
// agent-box MCP pipe. Runs inside a box as an MCP command server:
//
//   node agentbox-mcp.js ENTRY
//
// It knows no MCP and holds no secret of its own. It opens one long-lived
// request, POST /v1/mcp/ENTRY, to the agent-box broker on the host, with the
// session's broker bearer (AGENTBOX_BROKER and AGENTBOX_BROKER_TOKEN, which the
// agent passes on to a command server). Every line on stdin goes into the
// request body unchanged; every line of the reply goes to stdout. The broker
// sends an empty line now and then to keep the stream alive: those are dropped
// here, never written to stdout. The server's own token stays on the host.
//
// The transport below repeats the one in agentbox-env.js on purpose: each
// script is a single file the box mounts.
'use strict';
const http = require('http');

const ep = process.env.AGENTBOX_BROKER || '';
const tok = process.env.AGENTBOX_BROKER_TOKEN || '';
// Test-only override of the wait for the response headers (default 10 s). It can
// only shorten the wait: a non-finite or junk value is ignored, a huge one is
// capped.
const openOverride = Number(process.env.AGENTBOX_MCP_OPEN_TIMEOUT_MS);
const openMs = Number.isFinite(openOverride) && openOverride > 0 ? Math.min(openOverride, 10000) : 10000;

const ENTRY_RE = /^[a-z0-9][a-z0-9_-]{0,62}$/;
const MAX_ERR_BODY = 65536;

function usage() {
  process.stderr.write('usage: agentbox-mcp.js ENTRY\n');
  process.exit(2);
}

function fail(msg) {
  process.stderr.write('agentbox-mcp: ' + msg + '\n');
  process.exit(1);
}

// clean strips control characters from a broker string and caps it (the broker
// is trusted; this is defence in depth for the terminal).
function clean(s) {
  return String(s).replace(/[\x00-\x1f\x7f]/g, ' ').trim().slice(0, 500);
}

function main() {
  const argv = process.argv.slice(2);
  if (argv.length !== 1 || !ENTRY_RE.test(argv[0])) return usage();
  if (!ep || !tok) fail('not a CuliBox session with a broker');
  const entry = argv[0];

  const opts = {
    method: 'POST',
    path: '/v1/mcp/' + entry,
    headers: {
      Authorization: 'Bearer ' + tok,
      'Content-Type': 'application/x-ndjson',
      'Transfer-Encoding': 'chunked',
    },
  };
  if (ep.startsWith('unix://')) {
    opts.socketPath = ep.slice('unix://'.length);
  } else {
    let u;
    try { u = new URL(ep); } catch (e) { return fail('bad AGENTBOX_BROKER ' + JSON.stringify(ep)); }
    if (u.protocol !== 'http:') return fail('AGENTBOX_BROKER must be unix:// or http://');
    opts.host = u.hostname;
    opts.port = u.port;
  }

  const CUT = 'connection to CuliBox closed before the reply was complete';
  let ended = false;
  let answered = false;
  let openTimer = null;
  // exit leaves once, after what is queued for stdout is flushed (a write to a
  // stdout that failed calls back at once with its error).
  const exit = (code) => {
    if (ended) return;
    ended = true;
    clearTimeout(openTimer);
    process.stdout.write('', () => process.exit(code));
  };
  // die says why on stderr, then leaves as exit does: the reply lines already
  // taken for stdout still reach the agent.
  const die = (msg) => {
    if (ended) return;
    ended = true;
    clearTimeout(openTimer);
    process.stderr.write('agentbox-mcp: ' + msg + '\n');
    process.stdout.write('', () => process.exit(1));
  };

  let req;
  try {
    req = http.request(opts, onResponse);
  } catch (e) {
    // A bad option (a token that is not a valid header value) throws here:
    // one line, never a stack. The message names the header, not its value.
    return die(clean(e && e.message));
  }

  function onResponse(res) {
    clearTimeout(openTimer);
    answered = true;
    // A connection that closes after the headers but before the body ends fires
    // neither 'end' nor 'error' on its own.
    res.on('error', (e) => die(e.message));
    res.on('close', () => { if (!res.complete) die(CUT); });

    if (res.statusCode !== 200) {
      let got = 0;
      const parts = [];
      res.on('data', (c) => {
        if (got < MAX_ERR_BODY) { parts.push(c.subarray(0, MAX_ERR_BODY - got)); got += parts[parts.length - 1].length; }
      });
      res.on('end', () => {
        const text = Buffer.concat(parts).toString('utf8');
        let msg = clean(text);
        try { const e = JSON.parse(text).error; if (typeof e === 'string' && e.trim() !== '') msg = clean(e); } catch (e) { /* not JSON */ }
        die(msg || 'broker returned HTTP ' + res.statusCode);
      });
      return;
    }

    // Split the body on '\n' by bytes (a multi-byte character may straddle two
    // chunks), drop empty lines (heartbeats) and write every other line, with
    // its newline, in one write.
    let pending = [];
    const flush = (out) => {
      if (out.length === 0) return;
      if (!process.stdout.write(Buffer.concat(out)) && !ended) {
        res.pause();
        process.stdout.once('drain', () => res.resume());
      }
    };
    res.on('data', (chunk) => {
      const out = [];
      let start = 0;
      for (;;) {
        const nl = chunk.indexOf(10, start);
        if (nl < 0) break;
        const piece = chunk.subarray(start, nl);
        start = nl + 1;
        let line = piece;
        if (pending.length) { pending.push(piece); line = Buffer.concat(pending); pending = []; }
        if (line.length === 0) continue;
        out.push(line, Buffer.from('\n'));
      }
      if (start < chunk.length) pending.push(chunk.subarray(start));
      flush(out);
    });
    res.on('end', () => {
      // A last line with no newline is still a line.
      if (pending.length) { const line = Buffer.concat(pending); pending = []; if (line.length) process.stdout.write(Buffer.concat([line, Buffer.from('\n')])); }
      exit(0);
    });
  }
  openTimer = setTimeout(() => {
    req.destroy();
    die('CuliBox did not answer within ' + openMs / 1000 + ' s');
  }, openMs);
  // A write that finds the connection gone (the broker answered and hung up
  // without reading the body) is the same cut as a reply that stops short.
  req.on('error', (e) => die(e.code === 'EPIPE' || e.code === 'ECONNRESET' ? CUT : e.message));
  // Last resort: whatever closed the request, something has been said by now.
  req.on('close', () => die(answered ? CUT : 'connection to CuliBox closed without a reply'));
  process.stdout.on('error', () => { req.destroy(); die('stdout closed'); });

  for (const sig of ['SIGTERM', 'SIGINT', 'SIGHUP']) {
    process.on(sig, () => { ended = true; req.destroy(); process.exit(0); });
  }
  // Send the headers now: node holds them until the first body byte, and an
  // idle agent would otherwise see neither a refusal nor the open timeout.
  req.flushHeaders();
  // Stdin goes into the request unchanged; its end ends the request, and the
  // broker then finishes what is in flight and ends the reply.
  process.stdin.on('error', () => req.end());
  process.stdin.pipe(req);
}

main();
