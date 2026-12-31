# Remote access and notifications

CuliBox listens on loopback (`127.0.0.1:8899`) by default and has no TLS of its own. This page is for reaching it from another machine and still getting desktop notifications.

## Why the address matters

Browsers only offer some features, including operating-system notifications, to a [secure context](https://developer.mozilla.org/en-US/docs/Web/Security/Secure_Contexts): a page served over HTTPS, or from `localhost` / `127.0.0.1`. The [Notification API](https://developer.mozilla.org/en-US/docs/Web/API/Notification) is one of them.

So `http://127.0.0.1:8899` on the machine that runs CuliBox gets notifications, and `https://...` does too. A plain `http://` address on a LAN or tailnet IP does not. There CuliBox falls back to what works anywhere: the attention chip, the optional chime and the tab title. Settings > Alerts says which case you are in.

CuliBox does not change how it is served for this. It has no built-in TLS, and you should not bind it to `0.0.0.0` on a public IP to make notifications work. Keep the bind on loopback or a private network and read [Security model](SECURITY.md) and the `allow_public` row in [Configuration](CONFIG.md) first. Both options below leave the bind on loopback.

## Option A: HTTPS on a tailnet name

[Tailscale Serve](https://tailscale.com/kb/1242/tailscale-serve) terminates HTTPS on the machine that runs CuliBox and proxies to the loopback port. You need HTTPS enabled for your tailnet (admin console, DNS page; see [Enabling HTTPS](https://tailscale.com/kb/1153/enabling-https)).

1. On the machine that runs CuliBox:

   ```sh
   tailscale serve --bg --https=443 http://127.0.0.1:8899
   ```

   The address is then `https://<machine>.<tailnet>.ts.net`. The proxy is expected to forward the browser's `Host` header (the tailnet name) rather than rewrite it; if you see "host not allowed", check the logged `Host` in step 2. To stop serving, repeat the command with `off` at the end.

2. Tell CuliBox to accept that name. CuliBox refuses any request whose `Host` is not on its allowlist (a DNS-rebinding defence), so add the name, without scheme or path, to `allowed_hosts` in `config.json`:

   ```json
   {
     "allowed_hosts": ["<machine>.<tailnet>.ts.net"]
   }
   ```

   Restart CuliBox. A refused request is answered with "host not allowed" and the refused `Host` is logged, so you can check the exact value to add. See [Configuration](CONFIG.md).

3. Open `https://<machine>.<tailnet>.ts.net` and allow notifications when the browser asks.

### Installing on a phone, and one app per origin

On an Android phone, Chrome's menu offers Install app (or Add to Home screen) for CuliBox when it is opened over HTTPS or from `localhost`, so the `https://<machine>.<tailnet>.ts.net` address above qualifies. Over plain `http` to an IP address, Chrome adds only a shortcut that opens a browser tab. CuliBox ships a web app manifest and icons and has no service worker, so nothing is cached on the phone and the installed app needs the same connection as the browser. The manifest is requested with the session's cookies (`crossorigin="use-credentials"`), so an access proxy in front, such as Cloudflare Access, can let it through; this has not been checked behind Cloudflare Access yet. The install itself has been checked against Chromium's installability rules, not on a real phone yet.

A browser keeps cookies, storage and script access per origin, and an origin is scheme + host + port. Two web apps on one origin share all of it, and only one installed app per origin is clean. So give CuliBox its own origin: its own HTTPS port or its own name on the tailnet. Never serve it under a path of an origin that another web app uses.

To give it its own HTTPS port, pick a port that Tailscale Serve allows for HTTPS and that nothing else on the machine uses, set `PORT` to it in your shell, and run:

```sh
tailscale serve --bg --https=${PORT:?} http://127.0.0.1:8899
```

The address is then `https://<machine>.<tailnet>.ts.net:<port>`. Because the port is not 443, the browser sends it in the `Host` header and CuliBox compares the whole value, so the entry in `allowed_hosts` must carry it:

```json
{
  "allowed_hosts": ["<machine>.<tailnet>.ts.net:<port>"]
}
```

Restart CuliBox. The name alone, without the port, would be refused with "host not allowed". With the default port 443 the browser leaves the port out, and the name alone is the right entry.

Before you enable it: per Tailscale's HTTPS docs, every certificate is recorded in public Certificate Transparency logs, including the full name of each machine that gets one. Do not use this if the machine name is sensitive.

Any reverse proxy you run yourself that serves HTTPS to the loopback port works the same way: add its public name to `allowed_hosts`.

## Option B: SSH port forward

No certificate, no config change, and nothing exposed. On the machine you browse from:

```sh
ssh -L 8899:127.0.0.1:8899 <user>@<host>
```

Leave it running and open `http://127.0.0.1:8899`. That is a localhost origin, so it is a secure context and notifications work. The `Host` is `127.0.0.1:8899`, which CuliBox already accepts. That holds only when the local port equals the port CuliBox binds to: CuliBox accepts the loopback names (`127.0.0.1`, `localhost`, `::1`) only on its own bind port.

If local port 8899 is taken, pick another, for example `-L 9000:127.0.0.1:8899`, and open `http://127.0.0.1:9000`. That `Host` (`127.0.0.1:9000`) is not accepted and is answered with "host not allowed", so add it to `allowed_hosts` first:

```json
{
  "allowed_hosts": ["127.0.0.1:9000"]
}
```

Restart CuliBox. Notifications are tied to the origin, so allow them again for it.

## Two machines

When CuliBox runs on more than one of your machines, each one can show the others in its sidebar: a row per machine with how many agents wait for you, work or have finished. A click on the row opens that CuliBox in the same tab. The first click after you add it signs you in there; later, and in another browser, it asks for that machine's own password or login token. The machines do not talk to each other: your browser asks each one.

### Add the other machine

1. On the other machine, open **Settings › Servers**, check the address in the field and press **Copy link**.
2. On this one, open **Settings › Servers**, press **Add server** and paste the link.
3. Press **Open** beside it, or its row in the sidebar, within 10 minutes of **Copy link**. This browser is then signed in there, for as long as after any login.

The sign-in works once. For another browser, or after the 10 minutes, press **Copy link** again and paste the new link under **Add server**: a machine that is in the list already is not added twice, only this browser is signed in. Until it is used or 10 minutes old, treat the link like a password.

For the other direction, do the same the other way round. Besides that one sign-in, the link holds a key that opens the name, the colour and the three counts of that machine and nothing else ([Security](SECURITY.md#other-servers)). To take both back, press **Remove** beside "Link made" on the machine that made it. A list holds up to 10 machines, and a machine makes up to 20 links.

The address must be one that the device in your hand can open: `https://`, or `http://` with an IP address of your private network. A machine name over `http://` (`http://my-server:8899`) cannot go in a link, because on another network that name can be another machine. When you open CuliBox that way, the field has its IP address instead, if CuliBox answers at that address. Both machines need v0.86.0 or later, and v0.90.0 or later for the sign-in: an older CuliBox says that a newer one's link is not a server link.

| The row says | What it means |
|---|---|
| `no answer`, `no answer for 5m` | That machine sleeps, CuliBox is stopped there, or this device cannot reach it. It comes back by itself. |
| `link removed` | The link was removed on that machine. Remove the row, and add it again with a new link. |
| `state needs https` | This page is on `https` and that machine on `http`, and a browser does not let the one read the other. A click still opens it. Give the other machine an `https` address (Option A). |

### Give a machine your own name

A row shows the name that machine gives: its `env_label`, else its host name. To see another one, press **Rename** beside it in **Settings › Servers**. The name is kept on this CuliBox only and changes nothing on the other machine. Save an empty field to go back to the name it gives. Do not change `env_label` for this: it also marks that machine's boxes (see [Configuration](CONFIG.md)).

### A machine that answers only on itself

A CuliBox on a PC that you open at `http://127.0.0.1:8899` has no address for your other devices, so Settings says "Other machines cannot reach this CuliBox yet". Give it one with [Option A](#option-a-https-on-a-tailnet-name), then open CuliBox at that address and copy the link there. Use that address on the PC itself too: the PC and your phone then have the same page and the same list.

A tailnet that lets every device reach every other one also lets your servers reach your PC. To let your own devices reach it and leave the servers out, [tag the servers](https://tailscale.com/kb/1068/tags) and use a [grant](https://tailscale.com/docs/reference/syntax/grants) to `autogroup:self`, which covers devices you own and signed in to yourself, never tagged ones:

```json
{
  "grants": [
    {"src": ["autogroup:member"], "dst": ["autogroup:self"], "ip": ["*"]},
    {"src": ["autogroup:member"], "dst": ["tag:server"], "ip": ["tcp:22", "tcp:443"]}
  ]
}
```

`tag:server` and the ports are an example: keep what your tailnet needs. Rules only add access, so a rule that allows everything (`"src": ["*"], "dst": ["*"]`) must go, or the two above change nothing. Read your whole policy before you save it.

### Good to know

- **Two CuliBox on one host name share the sign-in.** A browser keeps a cookie per host name, whatever the port, so signing in to one signs you out of the other. The counts still work. Give each one its own name to stay signed in to both.
- **A sign-in in front of CuliBox blocks the counts.** Behind a front door such as Cloudflare Access, the request for the counts is sent to its sign-in page and the row says `no answer`. A click still opens the machine. Do not open the whole address for this.
- **One Telegram bot per machine.** Two CuliBox with one bot token take each other's messages. Make a second bot for the second machine (see [Telegram](TELEGRAM.md)).
- **The list belongs to the CuliBox, not to the browser.** Your phone and your PC see the same rows on the same address.
