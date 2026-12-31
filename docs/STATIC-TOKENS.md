# Static tokens for agents

Some services have no short-lived credential to mint: Grafana service-account tokens, Sentry auth tokens, Atlassian API tokens, a GitHub personal access token. A profile (a project) can bind **static token entries** that you define once, on the Credentials screen. The agent gets a token only for one command at a time, through a small wrapper, `agentbox-env`. In a box, the box's egress is opened to exactly the hosts the entry names. A project with tokens can be saved as Host (`runtime: "host"`) and then opens there; one saved as Box can still be started on Host (from New session, or the API with `host_drops_bindings: true`). On Host the tokens are the default credentials, not a limit: `agentbox-env` fetches each token per command through the broker, and the token is never put in the session's environment, but the agent keeps your full access to this machine, and any process of yours can ask the broker while the session lives, and, for a project saved as Host, through `culibox env` at any other time the store is open (a token from a file or an environment variable: whenever CuliBox runs). A script outside a session can get them with [`culibox env`](#in-a-script-without-a-session). Egress entries do not apply on Host, and token MCP servers start through the wrapper. Host needs no `node`: the wrapper runs the `culibox` program. On macOS a boxed session goes through the websites list like on Linux (the list and the token wrapper are both verified on a Mac; see [docs/MACOS.md](MACOS.md#every-box)).

## What this does and does not protect against

- **The agent can read a bound token.** It can run `agentbox-env grafana-prod -- env`, read the child's environment, or call the broker socket itself.
- What it prevents is accidental exposure: the token is not inherited by every process and MCP server in the box, does not show up in `env` dumps and is not pasted into transcripts. You also get an audit row per fetch, an egress lock and scoping to the hosts you list.
- It does not stop a deliberate read, and the token outlives the session. The UI says so next to the picker: *"The agent can read this token. It is long-lived and is not revoked when the session ends."*
- **Egress is per session, not per process.** Once an entry is bound, every process in the box can reach that entry's hosts, not only the `agentbox-env` child.

## Set up

**1. Define the entry.** Open **Settings → Credentials**, choose **Add credential → Add service token**, and pick the provider: Sentry, Grafana, Datadog, PagerDuty, Atlassian, a GitHub personal access token, or **Other** (for anything else, and for Atlassian Server and Data Center; you give the provider name, the variable names that carry the token and the hosts). The Atlassian template asks for the **Site address** (for example `https://your-site.atlassian.net`), the **Email** and the **API token**; it takes a classic or a scoped API token. The provider fills in the variable names and the egress host from the Region, URL or Site you enter. Give the entry a name, an optional label, tick **prod** if it is production, and paste the value. The value goes into the [encrypted store](STORE.md) and is never shown again; if there is no store yet, the screen offers to create it (you can add a value while the store is locked). The entry takes effect at once: no restart is needed, and a profile can bind it straight away. An entry made here has no `mcp` server and no `file` or `env` value reference; those are `config.json` only.

**Atlassian: classic and scoped tokens.** The one Atlassian form takes either kind. **Token kind** starts on **Detect**: CuliBox works out the kind (and, for a scoped token, your site's Cloud ID) when you save.

- A classic API token reads Jira and Confluence with the full power of your account, at your site address.
- A scoped API token is made for one app, Jira or Confluence, with the scopes you pick, and works only through `https://api.atlassian.com/ex/jira/<cloudId>` or `https://api.atlassian.com/ex/confluence/<cloudId>`. Give it read scopes only: for Jira `read:jira-work` and `read:jira-user`, for Confluence `search:confluence` and `read:page:confluence`. Make one token per app.

What detection does, in order:

1. For a site ending in `.atlassian.net`, it reads the Cloud ID from `https://<site>/_edge/tenant_info`. That request carries no token. The form does not ask for a Cloud ID at the start. It shows the field only after a Detect that had no Cloud ID to try the scoped kinds with (the site is not on `.atlassian.net`, or the lookup failed), or when you choose a scoped kind by hand.
2. It tries the token: as a classic token at your site (`/rest/api/2/myself`, then `/wiki/rest/api/user/current`), then as a Jira-scoped token and a Confluence-scoped token through `api.atlassian.com`. The first request that succeeds decides the kind.
3. If none succeeds, nothing is saved. The form says what the tries came back with, one line for each kind of answer (a 401 from every host is one line). The token stays in its field: you choose the kind yourself, enter the Cloud ID if the form asks for it, and save again. A kind you choose by hand is saved without the token being tried.

Every one of these requests is limited the same way:

- It goes only to a host the kind opens: the lookup to your site (the host is checked to end in `.atlassian.net`), the probes to your site or to `api.atlassian.com`.
- HTTPS on port 443 only, no redirect is followed, and the request stops after 5 seconds.
- CuliBox reads at most 64 KiB of the answer, uses it only to find the Cloud ID, and never stores or logs it.
- Addresses that are private, loopback or link-local are refused.
- The token goes only in the `Authorization: Basic` header, never in a URL.
- Each request writes one audit row with the token's name, the kind tried, the host and the status or the kind of error. Never the value, never the answer. If that row cannot be written, the save fails.

What a saved token carries:

- Every new Atlassian token also sets `ATLASSIAN_SITE_URL` to your site address. `CONFLUENCE_URL` always ends in `/wiki`.
- A scoped token opens `api.atlassian.com` for the boxes that bind it. Every Atlassian customer shares that host, so it is the same kind of opening as `sentry.io` or `api.github.com`. It cuts both ways. A scoped token gives an agent less power over your data than a classic one, which has your whole account's power. But the box's proxy filters by hostname only, so a box bound to a scoped token can reach `api.atlassian.com` for any site, and anything the agent carries or is fed (a prompt injection, for example) can use it to send data to someone else's Atlassian. A classic token on `your-site.atlassian.net` opens only your site. See [Security](SECURITY.md#known-limits).
- A Jira-scoped token starts the Library Atlassian server with the Jira tools only (not measured with a real token).
- A Confluence-scoped token leaves the Library Atlassian server out, and the start note says so: `mcp-atlassian` cannot read Confluence with a scoped token (from its code, not measured with a real token). Use the CLI instead, with the `CONFLUENCE_URL` the token sets:

```text
agentbox-env confluence-prod -- sh -c 'curl -sf -u "$CONFLUENCE_USERNAME:$CONFLUENCE_API_TOKEN" "$CONFLUENCE_URL/rest/api/search?cql=type=page"'
```

The search path `/rest/api/search` through the gateway with a scoped token comes from earlier use of a scoped token and from an issue table in the `mcp-atlassian` project's public tracker. It has not been measured here with a real token.

Replacing a token's value (Edit, **Replace the value**) runs detection again for a token made from the Atlassian template; a token made before templates existed is edited with no check. If the new value is of another kind, it is saved as that kind and the form says so in one line. If the provider answers about the token's own kind (refused, or short of a scope), the old value is kept. If it gives no answer about that kind (it cannot be reached, it is down, or it answers with another error such as 404 or 429), the new value is saved under the token's kind without a check, and the form says so. A classic token on a custom domain cannot become a scoped one this way, because the edit has no Cloud ID field: delete the token and add it again.

Two other providers warn at save, from the token's first characters only: a Sentry organization token (`sntrys_`, it can do CI work only and cannot read issues) and a Grafana Cloud access policy token (`glc_`, the Grafana server needs a service account token, `glsa_`). They are saved, with the warning shown.

An entry can also be declared in `config.json`, which is read at daemon start, so adding or editing one needs a restart. The Credentials screen lists it as defined in `config.json` and does not edit or delete it. This is the only way to use a token file, the daemon's environment, an MCP server or a private egress host. Put the token in a file owned by the user that runs CuliBox, a regular file (not a symlink) with mode `0600` or tighter, in the daemon's own environment, or in the store. The full entry:

```json
"static_tokens": [
  { "name": "grafana-prod", "provider": "grafana", "label": "Grafana", "prod": true,
    "value": { "type": "file", "path": "/etc/agent-box/tokens/grafana-prod" },
    "env": ["GRAFANA_SERVICE_ACCOUNT_TOKEN"],
    "config_env": { "GRAFANA_URL": "https://grafana.example.com" },
    "egress": [ { "host": "grafana.example.com" } ],
    "mcp": { "server": "grafana-prod", "command": "mcp-grafana" } }
]
```

| Field | Rules |
|---|---|
| `name` | Required, unique. `^[a-z0-9][a-z0-9-]{0,62}$`. Profiles refer to the entry by it. |
| `value` | Required. Where the token lives: `{"type": "file", "path": "<absolute path>"}` (0600, owned by the user that runs CuliBox, not a symlink), `{"type": "env", "var": "<NAME>"}` (the daemon's own environment; a name starting with `AB_`, or the `password_env` variable, is refused), or `{"type": "store", "id": "<id>"}` (an entry in the encrypted secret store). Any other type is refused with `unsupported reference type "..." (want "file", "env" or "store")`. One trailing newline is trimmed; an empty value or one with a control character is refused. The reference is read at each fetch and never cached. |
| `env` | Required, 1 to 4 variable names (`^[A-Za-z_][A-Za-z0-9_]*$`) that carry the token. Names that change how programs run or connect (`PATH`, `HOME`, `NODE_OPTIONS`, `LD_*`, `*_proxy`, `npm_config_*`, `GIT_SSH*`, `AWS_*` credential variables, `AGENTBOX_*`, `AB_*` and similar) are refused. Names that only carry a token, such as `GH_TOKEN`, are allowed. |
| `config_env` | Optional, up to 16 `NAME: value` pairs set next to the token (a URL, an org). Values up to 1024 bytes, no control characters, no name also in `env`. **Not secret**: it shows in the UI, in `agentbox-env --list` and possibly in audit rows. Never put a secret here. |
| `egress` | Up to 16 hosts the entry's boxes may reach. Each is an exact lowercase DNS name: no `*.` wildcard (a shared domain like `*.atlassian.net` would open every tenant) and no IP address. See [self-hosted services](#self-hosted-services) for `port`, `private` and `cidr`. An entry with no `egress` can only serve as a GitHub PAT owner. |
| `mcp` | Optional. A box-side MCP server that uses this token: `server` (`^[a-z0-9][a-z0-9_-]{0,62}$`, unique across entries), `command`, `args` (up to 32, none containing `${`) and `extra` (up to 4 other entries the server also reads; each must be bound to the same profile). |
| `provider`, `label`, `description` | Optional, for the UI and `--list`. `provider` is `^[a-z0-9][a-z0-9-]{0,31}$` and groups the picker. `label` is at most 32 characters, `description` at most 200. |
| `prod` | Optional. Shows a "production" chip in the picker and a `[prod]` mark in `--list`. A label only: it changes no behaviour. |

**2. Bind it to a profile.** Set the profile's runtime to Box or Host, then tick the entries in the profile form's **Tokens** block. A project that names no runtime is saved as Box with its first credential, also where the instance's default is Host. In `config.json` or the profile's JSON, set `"runtime": "box"` or `"host"` explicitly (without it: `tokens require runtime: box or host (set it explicitly)`) and list the names:

```json
{ "name": "claude-ops", "bin": "claude", "runtime": "box", "tokens": ["grafana-prod"] }
```

A profile binds at most 16 entries, with no duplicates, and each must be defined. A name that would set a variable the profile already sets (in `env`, `secrets` or an option's env) is refused. A bound session's box is keyed by its token entries, so changing an entry gives the profile a new box. A project that turns on a Library server that needs a token also gets a box keyed on that server (its name, address, host and token entry), so adding or removing one gives it another box.

## How the agent uses it

```sh
agentbox-env grafana-prod -- sh -c 'curl -H "Authorization: Bearer $GRAFANA_SERVICE_ACCOUNT_TOKEN" ...'
agentbox-env NAME [NAME...] -- CMD [ARGS...]   # run CMD with those tokens in its environment only
agentbox-env --list                            # what is bound; never a value
```

`agentbox-env` asks the broker for each named token, then runs `CMD` (no shell, so a `$VAR` you type is expanded by your own shell before the token exists; wrap such a command in `sh -c '...'`) with the token and the entry's `config_env` in that one process's environment. Nothing is fetched until it runs; if any fetch fails, or two named entries would set the same variable, nothing runs. `--list` reads `/opt/agentbox/tokens.json` (on Host, `tokens.json` in the session's own folder), which holds names, labels, hosts and `config_env` but no token.

At start, CuliBox tells a boxed Claude session which credentials it has: the names, which are PROD and how to use each kind. It never tells it a value, an account or a role. `agentbox-env --list` shows the details. Name entries so the agent can tell them apart (`sentry-prod`, `sentry-staging`): the note carries names and the PROD mark, never labels or descriptions.

One box can hold several environments of the same service. Give each its own entry, with distinct `mcp.server` names, and bind both:

```json
{ "name": "sentry-staging", "provider": "sentry", "value": { "type": "file", "path": "/etc/agent-box/tokens/sentry-staging" },
  "env": ["SENTRY_ACCESS_TOKEN"], "egress": [ { "host": "sentry.io" } ],
  "mcp": { "server": "sentry-staging", "command": "sentry-mcp" } },
{ "name": "sentry-prod", "provider": "sentry", "prod": true, "value": { "type": "file", "path": "/etc/agent-box/tokens/sentry-prod" },
  "env": ["SENTRY_ACCESS_TOKEN"], "egress": [ { "host": "sentry.io" } ],
  "mcp": { "server": "sentry-prod", "command": "sentry-mcp" } }
```

The two share a variable name, which is fine: the agent picks one per command (`agentbox-env sentry-prod -- ...`). Naming both in one command is refused.


**MCP servers.** An entry's `mcp` adds a server to a per-session MCP config. The server is started through `agentbox-env`, so it gets its token only for its own process. The merge order is image servers, then entry servers: the first one with a given name wins and the other is listed as dropped. Your own MCP servers (your host MCP config) never reach a box, whatever the account's tick says: a box gets them only as Library entries you add (see [Upgrading](UPGRADING.md#your-own-skills-mcp-servers-and-plugins-move-to-the-library)). Your host MCP config is not modified. An entry is also left out, with a reason, when the box image lacks `agentbox-env` or the server's command. The shipped Library entries (Grafana, Sentry, Atlassian; see [Features](FEATURES.md#run-and-steer)) need no `mcp` block: a project that turns one on uses a token entry of its provider that it binds (a template-made one needs nothing more), and the server is started through `agentbox-env` in the same way. Sentry's server reads its token from `SENTRY_ACCESS_TOKEN`, while tokens made from the Sentry template carry `SENTRY_AUTH_TOKEN`, so the launch maps one to the other inside the wrapped process; no token value is ever on a command line; the server reads `SENTRY_URL` for a self-hosted address itself. If the project binds more than one token of the provider, it must say which ones the entry uses (or the entry is left out with a reason); CuliBox never picks one silently, and never ticks one for you.

<a id="several-tokens-per-entry"></a>**Several tokens for one entry.** A Library entry can use up to 8 tokens of its provider (a stdio server) or for its host (a remote one). In the project's page you tick them under Tokens (once 8 are ticked, the other ticks are off until you untick one), and the choice is saved with the project as a list (`"tokens": [...]`). A choice saved with the old single `"token"` key is still read, as a list of one. Each ticked token is its own server, so each one runs with only its own token:

- With one token, or when the project binds only one and you chose none, the server is named after the entry (`sentry`), as before.
- With two or more, the server takes the token's name when that starts with `<entry>-` (`sentry-prod`). Otherwise it is `<entry>-<token>`: the entry `sentry` with the token `acme-eu` gives `sentry-acme-eu`. So `sentry-prod` and `sentry-staging` are two servers, and the start note marks the PROD one: `MCP servers sentry-prod (PROD), sentry-staging`.
- A name longer than 63 characters is left out with a reason, never cut short. Rename the token. When two Library servers would get one name, the first is kept and the other is left out, with its grant.
- A ticked token that is no longer in the project is left out by itself, with its name shown (for a remote entry, a token that may no longer be sent to the entry's host; a remote entry's tokens are never bound to a project); the other ticks still start. When every ticked token is gone, the whole entry is left out with one line, and the project's page asks you to choose its tokens again (when another token can be used) or to add one.
- A left-out line that asks you to choose tokens, or says a ticked token is gone, has a **Choose tokens** button in New session and in the session's Access view. It opens the project's page at its Library block, where the ticks are.

The agent sees the token's name. With two or more tokens the server name holds it, and it is in the session's MCP config and the start note. This also holds for a remote entry, where the box never held the token's name before. A name is not a secret and the note already lists every bound token's name; the value, label and account are never shown. A session runs at most 16 remote (bearer) pipes in total, whatever the entry, because the broker keeps at most 16 open for one session. Past that, the session leaves the rest out, in the order the project lists its entries and their tokens, each with the line "more than 16 remote servers in one session"; New session and the start note show them as left out, never as loaded.

**Add access.** On the project's page, Add access on a "needs a token" line opens the Access picker. Its "New service token" item opens the form of that entry, and the token it makes comes from the entry's own recipe, so it always matches the entry. It is bound to the project but not ticked: you tick each token an entry uses yourself.

A token entry declared in `config.json` can still carry an `mcp` block, as above; that route is unchanged.

<a id="mcp-servers-that-use-a-library-token"></a>**A token a Library server uses.** A remote server in the [Library](FEATURES.md#run-and-steer) can name one of these entries as its token. CuliBox sends that token itself, from the host, as a Bearer header, to the one host the Library entry is on, and only if this entry lists that host in `egress` (exact host, port 443, not a private one). The token is not bound to the project: it is never given to the box and the agent cannot read it, so the rules above about a bound token do not apply to it. It is read from where it is kept (a file, or the store) for each message, so deleting the entry, taking the host off its `egress`, or locking the store stops the Library server at its next message, in a session that is already running too. With several tokens ticked, the entry gets one pipe and one grant per token, named as above. The broker runs every check above for each exchange, and the audit row records the token's name. When none is ticked, the entry uses its own token, as before. Each message that reaches the server is an audit row (entry, host, the token's name, outcome and size, never the token's value or the message). See [Security](SECURITY.md#the-library-mcp-route).

<a id="self-hosted-services"></a>**Self-hosted services.** Boxes reach other networks only through the egress proxy, on port 443 and public addresses. Two optional fields on an `egress` item relax that for one exact host:

| Field | Meaning |
|---|---|
| `port` | A TLS port other than 443 (1 to 65535; unset or 0 means 443). The proxy only tunnels with `CONNECT`, so this is for TLS services. There is no plain HTTP. |
| `private` and `cidr` | Allow this host to resolve to a private address. They go together, and `cidr` must lie inside `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` or `fc00::/7` (and not wider than that range; for IPv6 at least `/32`). `100.64.0.0/10` is refused because it holds Tailscale. The box's own subnet, the host's addresses and loopback are never reachable, whatever `cidr` says. Each tunnel opened through an exception is audited as `allowed_private`. |

```json
"egress": [ { "host": "grafana.corp.example", "port": 8443, "private": true, "cidr": "10.20.0.0/24" } ]
```

**Residual:** an exception trusts DNS for that one name. Whoever controls it can point it at any address inside `cidr`, so make `cidr` as narrow as the service. `culibox doctor` warns on a range wider than `/16` (IPv4) or `/48` (IPv6). The proxy dials from the host, so a VPN route on the host applies to these hosts.

**GitHub personal access tokens.** A `github` owner can name a token entry instead of an App: set `"token": "<entry>"` and leave `app` out (exactly one of the two). The entry's `value` is the PAT. It works for `git` and `gh` like an App, with these differences:

- A PAT is not narrowed by CuliBox. The binding's `permissions` do not apply, and the token may reach more than the listed repositories. `repos` is only checked by the broker: a request has to name one of them, and one that names no repository is refused with `name the repository: a personal access token is not scoped by CuliBox`. The `gh` wrapper fails closed when it cannot read the repository from `-R`.
- Nothing is revoked when the session ends: CuliBox cannot revoke a PAT.
- Each fetch counts against the same 60-per-minute limit as `agentbox-env` (App tokens keep their own 10 per minute) and writes an audit row.
- The profile form's owner picker offers PAT entries in a "Personal access tokens" group and shows the same caveat.

When you create the token on GitHub, make it a fine-grained one: only the repos you need, Contents read and write, Pull requests read and write, Metadata read; avoid Administration and "All repositories". CuliBox cannot read a fine-grained token's permissions or repository list; scope it on GitHub.

**Audit.** Every fetch writes a row to `audit.db` (session, profile, entry name, outcome) before the value leaves, never the value; if the row cannot be written, no token is returned. That is one row per token of an `agentbox-env` or [`culibox env`](#in-a-script-without-a-session) call, and one per `git` or `gh` call with a PAT owner. Only egress rows and the rows of Library MCP exchanges are pruned (`audit_egress_retention_days` in [Configuration](CONFIG.md)); token fetch rows are kept, so the table grows with use; plan for it.

## In a script, without a session

`culibox env` runs one command with a Host project's tokens, for a script that you start by hand or by a schedule.

```sh
culibox env [-project NAME] [-config PATH] TOKEN [TOKEN...] -- COMMAND [ARGS...]
```

It asks the running CuliBox for the named tokens and then replaces itself with `COMMAND`. The tokens and their `config_env` are in the environment of that process, and of what it starts. Ctrl-C, the exit code and the process id are the command's own, and so are the signals sent to it. No shell runs in between, so wrap a command that uses `$VAR` in `sh -c '...'`. All tokens or none: nothing runs when one is refused or two set the same variable. Flags go before the first token, and one call takes at most 16 tokens. It prints no value and has no list command; the names are on the project page.

**If the program that starts `culibox env` ignores some signals**, only HUP, INT and the terminal stop signals (TSTP, TTIN, TTOU) stay ignored in the command, so `nohup` works. The others do not: TERM has its usual effect again. To ignore TERM, set the trap inside the command:

```sh
culibox env example-llm -- sh -c 'trap "" TERM; exec ./report.sh'
```

It does not make a token safer: any program running as you can run it, an agent on Host included (see [Security](SECURITY.md#host-credentials)).

**Which project.**

- `-project NAME` names it.
- Without it, the project whose folder holds the current folder, with links resolved. The deepest such folder decides, whatever that project's tier. A project that works on a private copy counts with its copy and with the repo it copies.
- When the project that decides opens on Box, the command is refused, also when a Host project's folder lies above it, so a script never runs on another project's key unnoticed. A project that works on a private copy, or is set to never run on Host, counts as Box.
- A Host and a Box project on the same folder: the Host one. Two Host projects on it: refused; name one with `-project`.
- No project's folder holds the current folder: refused; name one with `-project`.

Only a project saved as Host (`runtime: "host"`) gives tokens, and only the ones ticked in it.

**Inside a Host session** that has credentials, `culibox env` uses that session's credentials, as `agentbox-env` does, and refuses `-project`. That keeps an agent from taking another project's token by accident. It is not a barrier.

**It needs CuliBox to run.** It reads the same config as `culibox serve` to find it: if you start CuliBox with `-config` or `CULIBOX_HOME`, give the script the same. It works without Docker.

**Run it as the user that runs CuliBox.** It does not use a socket that belongs to another user, and root is no exception, so a root cron job gets nothing: run the job as that user. It waits at most 60 s for the reply, on macOS also while a Keychain prompt is on screen.

**Your project files.** Outside a session, `culibox env` gets no token when CuliBox could not read `profiles.json` as it started, until the file is fixed and CuliBox is restarted. A hand edit of `profiles.json` or `config.json` counts after a restart, for `culibox env` too.

**Exit codes.**

| Code | When |
|---|---|
| the command's own | the command started |
| 1 | refused, and nothing ran: CuliBox is not running, the store is locked, the project opens on Box, the project has no such token, two tokens set one variable, or another reason in the message |
| 2 | wrong usage |
| 127 | the command cannot run |

The messages start with `culibox env:`. Three of them:

- `the store is locked; unlock it in CuliBox or run: culibox store unlock`
- `CuliBox is not running (no answer on <path>)`
- `<project> opens on Box, so its tokens are for its boxes. Set it to Host, or name a Host project with -project.`

**Limits and audit.** A project's commands can fetch 60 tokens a minute, counted apart from its sessions. Each token writes an audit row before any value leaves; the Audit page reads "example-llm given to a command in example-reports". The row names the project, not the program that asked.

**On a schedule: a systemd timer.** The names below are made up. Put both files in `~/.config/systemd/user/`:

```ini
# example-report.service
[Unit]
Description=Example weekly report

[Service]
Type=oneshot
ExecStart=%h/.local/bin/culibox env -project example-reports example-llm example-chat -- %h/example/weekly-report.sh
```

```ini
# example-report.timer
[Unit]
Description=Run the example weekly report on Mondays

[Timer]
OnCalendar=Mon 08:00
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now example-report.timer
journalctl --user -u example-report.service    # why a run failed
```

A user timer runs while you are logged in; `loginctl enable-linger` keeps it running after that. The service gets the user manager's `PATH`, not your shell's, so give full paths.

**The store's lock.** On Linux the store is locked after every reboot, and `store.unlock_ttl` after the last unlock (7 days by default, see [Configuration](CONFIG.md)). A scheduled script whose token is in the store fails until someone unlocks it (`culibox store unlock`, or the web page). The failed run is not tried again. That is the store's design; `culibox env` does not change it.

## Copies of a key in your shell files

A key that you moved into CuliBox can still be set in an old place. `agentbox-env` and `culibox env` set their own value over it, so nothing breaks, but every other program still gets the old copy, with no audit row. For a project saved as Host with tokens, the project page (on a computer, not the phone's form) says where the variables of its ticked tokens are also set, for example `OPENAI_API_KEY is also set in ~/.zshrc:12. Delete that line to use only this one.`

- **Where it looks:** the startup files of sh, bash, zsh and fish in your home folder; the files they load by a plain path, two levels down; `~/.config/environment.d/*.conf`; `.env`, `.env.local` and `.envrc` in the project's folder; and CuliBox's own environment.
- **What it shows:** the variable, the file and the line, with **Copy** for the path and line. No value is returned, logged or kept. Only this page's signed-in browser can ask, not a device token.
- **CuliBox edits none of these files.** You delete the line.
- **What it says it could not read.** A file it cannot read is named as `could not be read`. Only plain files of up to 1 MiB are read; a larger one is named the same way. Past 64 files the page says there is more than CuliBox reads, and it says so too past 200 lines found or 1024 different paths in load lines.
- **What a clean answer does not mean.** It reads lines and runs nothing. Among what it does not see: a variable set by a command, a loop or `env`, an assignment after `{`, `(` or a pipe on the same line, a file loaded through a variable other than `HOME`, or a place outside the list above.
- A variable that a token defined in CuliBox reads its value from is that token's source, not a copy, and is not searched for. GitHub and AWS logins are not looked for.

It looks each time you open the project page. It does not watch the files.

## Limits and operations

- A running session keeps the entry it was spawned with, even across a daemon restart. Deleting an entry stops its fetches but not its egress; kill the session to cut an agent off.
- Entries made on the Credentials screen apply at once. `static_tokens` in `config.json` is read at daemon start only: adding, removing or editing an entry there needs a restart. The token itself is read at each fetch, so rotating a token file takes effect with no restart. An `env` reference is the daemon's environment, so changing it needs a restart too.
- A session may fetch at most 60 tokens a minute; more are refused with a rate-limit error. `culibox env` has its own 60 a minute for each project.
- `culibox doctor` prints a line per entry: whether its reference resolves (a file problem fails; an `env` variable unset in doctor's own shell is a warning, because the daemon reads its own environment) and a warning for a wide private `cidr`.
- The box image must ship `agentbox-env` and the MCP server binaries your entries use (Grafana, Sentry, Atlassian): use the image `culibox box setup` builds, or `ghcr.io/culiops/culibox` pinned by digest, and set `box_image` to it.
