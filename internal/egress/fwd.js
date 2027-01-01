'use strict';
// CuliBox: the way out of a box that has no network (#491).
//
// The box has one socket to CuliBox's egress proxy (@DIR@/s). Tools only speak
// TCP to a proxy, so this listens on the box's own loopback and copies bytes
// both ways. It reads nothing, decides nothing and holds no credential: the
// proxy does all of that, on the other side of the socket.
//
//   start  leave if something answers on the port; else start `run --keep` on
//          its own and wait until it does (at most 5 s). Always ends with 0.
//   serve  the forwarder. 98: the port is taken, do not try again.
const net = require('net');
const PORT = @PORT@;

function answers(cb) {
  const s = net.connect(PORT, '127.0.0.1');
  s.setTimeout(1000, () => s.destroy(new Error('no answer')));
  s.on('connect', () => { s.destroy(); cb(true); });
  s.on('error', () => cb(false));
}

function start() {
  answers((up) => {
    if (up) return;
    // detached: a session of its own, so a Ctrl-C in the box's terminal does not
    // reach it, and a command that waits for its children does not wait for it.
    const keep = require('child_process').spawn('/bin/sh', ['@DIR@/run', '--keep'],
      { cwd: '/', env: {}, detached: true, stdio: 'ignore' });
    keep.on('error', () => {});
    keep.unref();
    const until = Date.now() + 5000;
    const wait = () => answers((ok) => { if (!ok && Date.now() < until) setTimeout(wait, 10); });
    setTimeout(wait, 20);
  });
}

function serve() {
  process.title = 'culibox-egress'; // so `pkill node` in the box does not hit it
  const srv = net.createServer({ allowHalfOpen: true }, (tool) => {
    const proxy = net.connect({ path: '@DIR@/s', allowHalfOpen: true });
    const cut = () => { tool.destroy(); proxy.destroy(); };
    tool.on('error', cut);
    proxy.on('error', cut);
    // A side that closed without its end was cut: cut the other one too. After an
    // end the other side still has bytes to send, and pipe ends it behind them.
    tool.on('close', () => { if (!tool.readableEnded) proxy.destroy(); });
    proxy.on('close', () => { if (!proxy.readableEnded) tool.destroy(); });
    tool.pipe(proxy);
    proxy.pipe(tool);
  });
  srv.on('error', (e) => process.exit(e.code === 'EADDRINUSE' ? 98 : 1));
  srv.listen(PORT, '127.0.0.1');
}

if (process.argv[2] === 'start') start();
else if (process.argv[2] === 'serve') serve();
else process.exit(2);
