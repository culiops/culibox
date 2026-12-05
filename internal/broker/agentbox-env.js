#!/usr/bin/env node
// agent-box env wrapper. Runs inside a box (/opt/agentbox/agentbox-env.js), or
// on Host from the session's own dir (AGENTBOX_DIR).
//
//   agentbox-env NAME [NAME...] -- CMD [ARGS...]   run CMD with the named tokens in its env
//   agentbox-env --list                            show what is bound (never a value), plus
//                                                  each AWS connection's live write window
//
// It asks the agent-box broker on the host for each named static token, then runs
// CMD (no shell) with the token(s) in its env for that one process only. Nothing
// is fetched until the wrapper runs, and a token is never in the session env,
// never on disk and never printed. If any fetch fails, or two entries would set
// the same variable, nothing is run.
//
// The transport below repeats the one in agentbox-gh.js on purpose: each script
// is a single file the box mounts, and a binding's directory holds only what it
// needs.
'use strict';
const http = require('http');
const fs = require('fs');
const { spawn } = require('child_process');
const os = require('os');

const ep = process.env.AGENTBOX_BROKER || '';
const tok = process.env.AGENTBOX_BROKER_TOKEN || '';
// The listings sit in the binding's dir: /opt/agentbox in a box, the session's
// own dir on Host (AGENTBOX_DIR).
const dir = process.env.AGENTBOX_DIR || '/opt/agentbox';
// Test-only overrides: the listing paths, and the fetch timeout (default 10 s).
const listFile = process.env.AGENTBOX_ENV_LIST_FILE || dir + '/tokens.json';
const awsFile = process.env.AGENTBOX_ENV_AWS_FILE || dir + '/aws.json';
const ghFile = process.env.AGENTBOX_ENV_GITHUB_FILE || dir + '/github.json';
// The override can only shorten the default: a non-finite or junk value is ignored,
// a huge one is capped (Node turns an overflowing delay into a 1 ms timer).
const timeoutOverride = Number(process.env.AGENTBOX_ENV_TIMEOUT_MS);
const timeoutMs = Number.isFinite(timeoutOverride) && timeoutOverride > 0 ? Math.min(timeoutOverride, 10000) : 10000;

const USAGE = 'usage: agentbox-env NAME [NAME...] -- CMD [ARGS...]\n       agentbox-env --list\n';

function fail(msg, code) {
  process.stderr.write('agentbox-env: ' + msg + '\n');
  process.exit(code || 1);
}

function usage() {
  process.stderr.write(USAGE);
  process.exit(2);
}

// brokerPost sends one POST to the broker (unix socket or http://host:port, with
// the session's bearer) and calls cb exactly once (end, error, a connection cut
// mid-reply, timeout, oversize): cb(err) on a bad address, a transport
// error, a timeout or a reply over 64 KiB (err.kind is 'config', 'large' or 'net';
// err.message is the text to show), else cb(null, status, text).
function brokerPost(path, body, timeout, cb) {
  let done = false;
  const finish = (err, status, text) => { if (!done) { done = true; cb(err, status, text); } };
  const fail2 = (kind, msg) => { const e = new Error(msg); e.kind = kind; finish(e); };
  const opts = {
    method: 'POST', path, timeout,
    headers: { Authorization: 'Bearer ' + tok, 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body) },
  };
  if (ep.startsWith('unix://')) {
    opts.socketPath = ep.slice('unix://'.length);
  } else {
    let u;
    try { u = new URL(ep); } catch (e) { return fail2('config', 'bad AGENTBOX_BROKER ' + JSON.stringify(ep)); }
    if (u.protocol !== 'http:') return fail2('config', 'AGENTBOX_BROKER must be unix:// or http://');
    opts.host = u.hostname;
    opts.port = u.port;
  }
  const req = http.request(opts, (res) => {
    let out = '';
    res.setEncoding('utf8');
    res.on('data', (c) => {
      out += c;
      if (out.length > 65536) { fail2('large', 'broker reply too large'); req.destroy(); }
    });
    res.on('end', () => finish(null, res.statusCode, out));
    // A connection that closes after the headers but before the body ends fires
    // neither 'end' nor 'error' on its own.
    res.on('error', (e) => fail2('net', e.message));
    res.on('close', () => { if (!res.complete) fail2('net', 'connection closed before the reply was complete'); });
  });
  req.on('timeout', () => req.destroy(new Error('timed out after ' + timeout / 1000 + 's')));
  req.on('error', (e) => fail2('net', e.message));
  // Last resort: whatever closed the request, the callback has fired by now.
  req.on('close', () => fail2('net', 'connection closed without a reply'));
  req.end(body);
}

// fetchToken asks the broker for one named entry. cb gets the parsed reply
// ({ value, env, config_env }); every failure exits with "<name>: <message>".
function fetchToken(name, cb) {
  const die = (m) => fail(name + ': ' + m);
  brokerPost('/v1/static/token', JSON.stringify({ name }), timeoutMs, (err, status, out) => {
    if (err) return die(err.kind === 'net' ? 'CuliBox broker unreachable (' + err.message + ')' : err.message);
    if (status === 200) {
      let r = null;
      try { r = JSON.parse(out); } catch (e) { /* handled below */ }
      if (!r || typeof r.value !== 'string' || r.value === '' || !Array.isArray(r.env) || r.env.length === 0) {
        return die('broker reply had no token');
      }
      return cb(r);
    }
    let msg = out.trim();
    try { msg = JSON.parse(out).error || msg; } catch (e) { /* not JSON */ }
    die(msg || 'broker returned HTTP ' + status);
  });
}

// fetchAll fetches the names one after another (a failure names the first one
// that fails) and calls cb with the replies in the order given.
function fetchAll(names, cb) {
  const got = [];
  const next = () => {
    if (got.length === names.length) return cb(got);
    fetchToken(names[got.length], (r) => { got.push(r); next(); });
  };
  next();
}

// combine builds the child's env additions, or fails when two entries set one name.
function combine(names, replies) {
  const owner = {};
  const add = {};
  replies.forEach((r, i) => {
    const cfg = r.config_env && typeof r.config_env === 'object' ? r.config_env : {};
    for (const k of [...r.env, ...Object.keys(cfg)]) {
      if (Object.prototype.hasOwnProperty.call(owner, k)) fail(owner[k] + ' and ' + names[i] + ' both set ' + k + '; name one');
      owner[k] = names[i];
    }
    Object.assign(add, cfg);
    for (const k of r.env) add[k] = r.value;
  });
  return add;
}

function run(cmd, args, env) {
  // Handlers go in before spawn (see agentbox-gh.js runGh).
  let child;
  for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => child && child.kill(sig));
  child = spawn(cmd, args, { env, stdio: 'inherit' });
  child.on('error', (e) => fail('cannot run ' + cmd + ' (' + e.message + ')', 127));
  child.on('close', (code, signal) => {
    process.exit(signal ? 128 + (os.constants.signals[signal] || 0) : code);
  });
}

// readList reads one JSON listing. A missing file is null (the caller decides if
// that is an error); anything else that is not a list exits with `what`.
function readList(file, what) {
  let text;
  try { text = fs.readFileSync(file, 'utf8'); } catch (e) {
    if (e.code === 'ENOENT') return null;
    return fail('cannot read the ' + what + ' (' + e.message + ')');
  }
  try {
    const v = JSON.parse(text);
    if (!Array.isArray(v)) throw new Error('not a list');
    return v;
  } catch (e) { return fail('cannot read the ' + what + ' (' + e.message + ')'); }
}

// BASE_REASON mirrors awsprobe.ReasonText; anything else reads "check failed".
const BASE_REASON = {
  sso_expired: 'SSO expired',
  assume_denied: 'assume-role denied',
  simulate_denied: 'role cannot simulate itself',
  timeout: 'timed out',
  error: 'check failed',
  not_checked: 'not checked',
  probe_disabled: 'probe disabled',
};

function baseReasonText(r) {
  return Object.prototype.hasOwnProperty.call(BASE_REASON, r) ? BASE_REASON[r] : 'check failed';
}

// baseState reads a row's base-role fields. A missing or unknown state (an old
// box, a hand-edited file) is unverified, never "no writes".
function baseState(c) {
  if (c.base_access === 'writes' || c.base_access === 'none_found') return c.base_access;
  return 'unverified';
}

// clean strips control characters from a broker string and caps it at 200
// characters (the broker is trusted; this is defence in depth for the terminal).
function clean(s) {
  return String(s).replace(/[\x00-\x1f\x7f]/g, '').slice(0, 200);
}

const NO_WINDOW_STATE = 'broker reply had no window state';

// fetchWindow asks the broker for this session's live write-window state, once,
// for every connection. cb gets { reply } (top level checked: a valid `now` and
// a `connections` array) or { why } (the text for "unknown (<why>)"). Never exits.
function fetchWindow(cb) {
  if (!ep || !tok) return cb({ why: 'could not reach the CuliBox broker: AGENTBOX_BROKER or AGENTBOX_BROKER_TOKEN is unset' });
  brokerPost('/v1/aws/window', '{}', Math.min(timeoutMs, 3000), (err, status, out) => {
    if (err) {
      if (err.kind === 'large') return cb({ why: NO_WINDOW_STATE });
      return cb({ why: 'could not reach the CuliBox broker: ' + err.message });
    }
    let r = null;
    try { r = JSON.parse(out); } catch (e) { /* handled below */ }
    if (status !== 200) {
      const m = r && typeof r.error === 'string' ? clean(r.error) : '';
      return cb({ why: m || 'broker returned HTTP ' + status });
    }
    if (!r || typeof r !== 'object' || parseTime(r.now) === null || !Array.isArray(r.connections)) return cb({ why: NO_WINDOW_STATE });
    cb({ reply: r });
  });
}

// parseTime reads an RFC 3339 string into ms, or null for anything else.
function parseTime(s) {
  if (typeof s !== 'string' || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/.test(s)) return null;
  const t = Date.parse(s);
  return Number.isNaN(t) ? null : t;
}

// hhmm prints t (ms) as HH:MM UTC, rounded UP to the next minute when it has
// seconds or milliseconds, so an end or expiry never reads earlier than it is.
function hhmm(t) {
  const d = new Date(Math.ceil(t / 60000) * 60000);
  return String(d.getUTCHours()).padStart(2, '0') + ':' + String(d.getUTCMinutes()).padStart(2, '0') + ' UTC';
}

// windowInfo is one connection's `write window:` line and whether its window is
// open. c is its aws.json row; st is fetchWindow's result (or null: no request
// was needed, because no row is write-capable). A write-capable row the reply
// does not describe cleanly is "unknown", never "none".
function windowInfo(c, st) {
  if (c.write_capable !== true) return { line: '  write window: none (no write window can be granted on this connection)', open: false };
  const unknown = (why) => ({ line: '  write window: unknown (' + why + ')', open: false });
  if (!st || st.why) return unknown(st ? st.why : NO_WINDOW_STATE);
  const now = parseTime(st.reply.now);
  const row = st.reply.connections.find((x) => x && typeof x === 'object' && x.name === c.name);
  if (!row || (row.window !== 'open' && row.window !== 'none')) return unknown(NO_WINDOW_STATE);
  const opt = (k) => (row[k] === undefined ? undefined : parseTime(row[k]));
  const until = opt('until');
  const mints = opt('write_mints_until');
  const valid = opt('write_valid_until');
  if (until === null || mints === null || valid === null) return unknown(NO_WINDOW_STATE);
  if (row.role !== undefined && typeof row.role !== 'string') return unknown(NO_WINDOW_STATE);
  const role = row.role === undefined ? '' : clean(row.role);
  // Credentials already issued count only while they are still valid.
  const leftover = valid !== undefined && valid > now;
  if (leftover && role === '') return unknown(NO_WINDOW_STATE);
  const left = (t) => Math.max(0, Math.ceil((t - now) / 60000));
  if (row.window === 'open') {
    if (until === undefined || mints === undefined || role === '') return unknown(NO_WINDOW_STATE);
    let line = '  write window: open until ' + hhmm(until) + ' (' + left(until) + ' min left); new credentials use ';
    if (now <= mints) {
      line += 'the write role ' + role + ' until ' + hhmm(mints) + ', then the base role';
    } else {
      line += 'the base role';
      if (leftover) line += '; write credentials already issued (role ' + role + ') stay valid until ' + hhmm(valid);
    }
    return { line, open: true };
  }
  if (leftover) {
    return { line: '  write window: none; write credentials already issued (role ' + role + ') stay valid until ' + hhmm(valid) + ' (' + left(valid) + ' min left)', open: false };
  }
  const restarted = parseTime(st.reply.restarted_at);
  const hold = parseTime(st.reply.restart_hold_until);
  if (restarted !== null && hold !== null && now < hold) {
    return { line: '  write window: none; CuliBox restarted at ' + hhmm(restarted) + ', so write credentials this session was given before then may stay valid until ' + hhmm(hold) + ' at the latest', open: false };
  }
  return { line: '  write window: none', open: false };
}

function windowLine(c, st) {
  return windowInfo(c, st).line;
}

function awsSection(conns, st) {
  const blocks = conns.map((c) => {
    const head = [c.name];
    if (c.label) head.push('[' + c.label + ']');
    if (c.prod) head.push('[prod]');
    if (c.write_capable) head.push('[write-capable]');
    const state = baseState(c);
    if (state === 'writes') head.push('[role can write]');
    else if (state === 'unverified') head.push('[base role: unverified]');
    const win = windowInfo(c, st);
    if (win.open) head.push('[write window open]');
    const direct = c.mode === 'sso_direct';
    const role = String(c.role_arn || '').split('/').pop();
    const lines = [head.join(' '), '  account ' + c.account_id + ' · ' + (direct ? 'SSO role directly' : 'role ' + role) + ' · region ' + c.region];
    if (direct && state === 'none_found') {
      lines.push("  read-only: the permission set passed CuliBox's read-only check when this session started");
    } else if (state === 'writes') {
      const acts = Array.isArray(c.base_write_actions) ? c.base_write_actions.filter((a) => typeof a === 'string') : [];
      lines.push(acts.length ? '  base role allows: ' + acts.join(', ') : '  base role allows writes');
    } else if (state === 'none_found') {
      lines.push('  base role: no broad writes found (scoped grants not detected)');
    } else {
      lines.push('  base role: unverified (' + baseReasonText(c.base_access === 'unverified' ? (c.base_access_reason || 'not_checked') : 'not_checked') + ')');
    }
    lines.push(win.line);
    if (c.description) lines.push('  ' + c.description);
    lines.push('  use: aws --profile ' + c.name + ' …   terraform: provider "aws" { profile = "' + c.name + '" }');
    return lines.join('\n');
  });
  return 'AWS connections\n' + blocks.join('\n\n');
}

// githubSection lists each owner of the GitHub binding: its repos, the
// permissions (write ones first) and how to use it. Never a token or App name.
function githubSection(rows) {
  const strs = (a) => (Array.isArray(a) ? a.filter((x) => typeof x === 'string') : []);
  const blocks = rows.map((r) => {
    const perms = r.permissions && typeof r.permissions === 'object' ? r.permissions : {};
    const keys = Object.keys(perms).sort();
    const write = keys.filter((k) => perms[k] === 'write');
    const read = keys.filter((k) => perms[k] !== 'write');
    const groups = [];
    if (write.length) groups.push('write ' + write.join(', '));
    if (read.length) groups.push('read ' + read.join(', '));
    // CuliBox does not narrow a personal access token: never show it the App's permissions.
    const permLine = r.via === 'token' ? "the token's own (not narrowed by CuliBox)" : groups.join(' · ');
    return [
      r.owner + (r.via ? ' [' + r.via + ']' : ''),
      '  repos: ' + strs(r.repos).join(', '),
      '  permissions: ' + permLine,
      '  use: git and gh as usual',
    ].join('\n');
  });
  return 'GitHub\n' + blocks.join('\n\n');
}

function tokenSection(entries) {
  return entries.map((e) => {
    const head = [e.name];
    if (e.label) head.push('[' + e.label + ']');
    if (e.prod) head.push('[prod]');
    const lines = [head.join(' ')];
    if (e.provider) lines.push('  provider: ' + e.provider);
    if (e.description) lines.push('  ' + e.description);
    lines.push('  env: ' + (e.env || []).join(' '));
    const cfg = Object.entries(e.config_env || {}).map(([k, v]) => k + '=' + v);
    if (cfg.length) lines.push('  config: ' + cfg.join(' '));
    const hosts = (e.egress || []).map((h) => h.host + (h.port ? ':' + h.port : '') + (h.private ? ' (private)' : ''));
    if (hosts.length) lines.push('  hosts: ' + hosts.join(', '));
    if (e.mcp_server) lines.push('  mcp: ' + e.mcp_server);
    return lines.join('\n');
  }).join('\n\n');
}

// list prints the AWS connections (when aws.json exists), the GitHub binding
// (when github.json exists), then the tokens. A box with connections or GitHub
// and no tokens has no tokens.json, which is not an error; neither is a box
// written before github.json existed. Each AWS connection also gets its live
// write-window line (fetchWindow); a request that fails prints "unknown" and
// never fails the listing.
function list() {
  const conns = readList(awsFile, 'AWS connection list');
  const gh = readList(ghFile, 'GitHub list');
  let entries = readList(listFile, 'token list');
  if (entries === null) {
    if (conns === null && gh === null) return fail('cannot read the token list (ENOENT: no such file or directory, open ' + JSON.stringify(listFile) + ')');
    entries = [];
  }
  // One live request, only when some connection can write (none otherwise).
  const live = conns && conns.some((c) => c && c.write_capable === true);
  const print = (st) => {
    const sections = [];
    if (conns && conns.length) sections.push(awsSection(conns, st));
    if (gh && gh.length) sections.push(githubSection(gh));
    if (entries.length) sections.push(tokenSection(entries));
    if (sections.length === 0) return process.stdout.write('no credentials are bound to this session\n');
    process.stdout.write(sections.join('\n\n') + '\n');
  };
  if (live) fetchWindow(print); else print(null);
}

function main() {
  const argv = process.argv.slice(2);
  if (argv.length === 1 && argv[0] === '--list') return list();
  const sep = argv.indexOf('--');
  if (sep < 0) return usage();
  const names = argv.slice(0, sep);
  const [cmd, ...args] = argv.slice(sep + 1);
  if (names.length === 0 || !cmd || new Set(names).size !== names.length) return usage();
  if (!ep || !tok) fail('not a CuliBox session with tokens (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)');
  fetchAll(names, (replies) => {
    const add = combine(names, replies);
    run(cmd, args, { ...process.env, ...add });
  });
}

main();
