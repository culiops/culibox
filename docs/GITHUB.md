# GitHub access for agents

A profile (a project) can carry a `github` binding. The credential broker then mints short-lived GitHub App installation tokens for the repositories you list, read-only unless you allow write on contents, pull requests or issues, so the agent can `git clone`, `git fetch`, `git push` (when write is allowed) and use `gh` without a personal access token in the box. A project with the binding can be saved as Host (`runtime: "host"`) and then opens there; one saved as Box can still be started on Host (from New session, or the API with `host_drops_bindings: true`). On Host the binding is not a limit. When a session uses it, the broker serves that session over its own unix socket, and the Git and `gh` commands use it for the repositories you list. The session keeps your full access to this machine, so nothing stops it using other logins you have. To keep it on the binding without touching your files, the session resets your Git credential helpers for `github.com` (CuliBox's helper answers instead), rewrites `git@github.com:` and `ssh://git@github.com/` remotes to HTTPS, and points `GH_CONFIG_DIR` at a per-session folder, so your personal `gh` login is hidden; your own Git config and `~/.config/gh` are not edited. Your shell's rc files can still export `GH_TOKEN` or `GITHUB_TOKEN`, and a Git rule of your own such as `url."git@github.com:".insteadOf=https://github.com/` still sends HTTPS remotes over your SSH key. There is no `GH_REPO` default on Host, and egress entries do not apply. Host needs no `node`: the helpers run the `culibox` program. The binding also works in Host sessions on a machine without Docker. Saving a project as Host does not change which login a start uses: when CuliBox detects your own GitHub login, a new session by default still uses your login instead of the binding, so `git` and `gh` there are not held to the listed repositories or to read-only (see [Push from Host](#push-from-host)). On macOS its box goes through the same websites list as on Linux (the list is verified on a Mac; minting GitHub tokens there is not yet), and an existing VM needs `culibox box setup -recreate` once (see [docs/MACOS.md](MACOS.md#every-box)).

**1. Create the GitHub App.** The in-app guide (**How to create the App**, under Settings › Credentials › Add credential › Add GitHub › GitHub App) lists the permissions to tick. Give it read access, and add write on Contents, Pull requests and Issues only if agents should push and open PRs. For an app that watches security alerts, tick one more permission ([Apps that read GitHub](#apps-that-read-github)). Make it public ("Any account") if you will install it on more than its owner account; otherwise create it under the org that owns the repos. Install it on each owner you want to reach and select the repositories. Generate a private key and note the App's client id.

**2. Add the App to CuliBox.** On the same screen, give the App a name, enter its client id and paste the private key (the whole `.pem`, BEGIN and END lines included). The key goes into the [encrypted store](STORE.md) as `gh-<name>-key` and is never shown again; if there is no store yet the screen offers to create it. The App takes effect at once: no restart is needed. (Choosing **Personal access token** on the same screen is the simpler, less safe route; see the GitHub personal access tokens paragraph in [Static tokens for agents](STATIC-TOKENS.md).)

An App can also be declared in `config.json` (see the `github_apps` row in [Configuration](CONFIG.md)), which is read at daemon start, so adding or editing one there needs a restart. The Credentials screen lists it as defined in `config.json` and does not edit or delete it. To keep the key in a file instead of the store, choose **Advanced: use a file instead** on the screen (or use `config.json`): a regular file (not a symlink) owned by the daemon user, with mode `0600` or tighter.

```json
"github_apps": [
  { "name": "my-org", "client_id": "Iv23liXXXXXXXXXXXXXX",
    "private_key": { "type": "file", "path": "/home/me/.config/culibox/my-org.pem" } }
]
```

`private_key` is the same reference type as a static token's `value`, so `{"type": "env", "var": "<NAME>"}` and `{"type": "store", "id": "<id>"}` work too.

The key is never copied into a box. For a key file, CuliBox reads it once per daemon run and caches it after the first load, so after you rotate or change the key file, restart CuliBox. When a bound session spawns, CuliBox checks that the App is configured and its key loads (no network call), and refuses the spawn if not.

**3. Add the binding to a profile.** Set the profile's runtime to Box or Host, then fill in the GitHub section of the profile form. In `config.json` or the profile's JSON, set `"runtime": "box"` or `"host"` explicitly (without it: `github binding requires runtime: box or host (set it explicitly)`) and write the binding:

```json
"github": {
  "owners": [
    { "owner": "my-org", "app": "my-org", "repos": ["api", "web"] }
  ]
}
```

| Field | Meaning |
|---|---|
| `owners[].owner` | The account or organisation that owns the repos. |
| `owners[].app` | The `name` of a `github_apps` entry that is installed on that owner. |
| `owners[].repos` | The repositories a token may reach (up to 100 per owner). |
| `permissions` | Optional. The default is `actions`, `checks`, `contents`, `pull_requests`, `issues` and `metadata`, all `"read"`; `statuses` can be added. `contents`, `pull_requests` and `issues` may be `"write"`; every other key is `"read"` only, and any other value is refused. |
| `egress_allow` | Optional extra websites for this binding's boxes, on top of the GitHub hosts below. |
| `app_permissions` | Optional. What apps of the project may read on top of `permissions`. Sessions never get it. See [Configuration](CONFIG.md#github-permissions-for-apps). |

The box image must include `gh`: use the image `culibox box setup` builds, or `ghcr.io/culiops/culibox` pinned by digest, and set `box_image` to it (see `box setup` in [From source (manual)](INSTALL.md#from-source-manual)).

## How the agent uses it

At start, CuliBox tells a boxed Claude session which credentials it has: the names, which are PROD and how to use each kind. It never tells it a value, an account or a role. A personal access token is described as having its own scopes, because CuliBox does not narrow it. `agentbox-env --list` shows the details:

```sh
$ agentbox-env --list
GitHub
culiops [app]
  repos: agent-box, tech-advisor
  permissions: write issues · read contents, metadata
  use: git and gh as usual
```

An owner bound with a personal access token shows `permissions: the token's own (not narrowed by CuliBox)`.

- `git` over HTTPS to `github.com` asks the broker for a token through a credential helper. Nothing is stored and no token is in the environment.
- `gh` is a thin wrapper that fetches a token for the repo's owner and sets `GH_TOKEN` only on the real `gh` process it starts. In a clone-mode box, `GH_REPO` is set from the host repo's `origin` when that repo is in the binding, because the box's own `origin` is a host path.
- Each token lasts one hour (GitHub's fixed lifetime for installation tokens), covers only the repos you listed and the permissions you chose, and is reused until 10 minutes before it expires.
- Two sessions with an identical binding share one box and one uid, so their audit rows are effectively per box. That is no scope escalation: both hold the same scope.
- Every mint is written to the audit log (`audit.db`) with the session, owner and installation, never the token. If that row cannot be written, no token is returned.
- Tokens are revoked at GitHub when the agent exits or you kill the session, and on a clean daemon shutdown. If the daemon crashes, they are left to expire, at most one hour later.

**Egress.** A GitHub-bound box may also reach `api.github.com`, `codeload.github.com`, `results-receiver.actions.githubusercontent.com` and `productionresultssa<N>.blob.core.windows.net` (the Actions log shards `productionresultssa0` to `productionresultssa199` except 22, never `*.blob.core.windows.net`), plus the binding's `egress_allow`. `github.com` is already in the built-in list.

### Push from Host

A binding made with `contents: read` cannot push. On Host, a session can use your own GitHub login instead of the binding (see `host_own_login` in [CONFIG.md](CONFIG.md)). Change on the Host card picks "your login" or "the project's binding" for one start, whether or not CuliBox detected a login. New session also starts on your login by default when it detects one (a `gh` login, `GH_TOKEN`/`GITHUB_TOKEN`, or `~/.git-credentials`). A credential CuliBox does not detect (one only in a git credential helper such as `osxkeychain`, Git Credential Manager or libsecret, or an SSH key) is not used by default: on Host a GitHub binding sends `git@github.com:` remotes over HTTPS through the binding, so pick "your login" under Change (desktop), or send `host_own_login: ["github"]` from the API, before such a push. With no login at all, sign in on this machine (`gh auth login`), then start a new session. The session then uses your own git credential helpers, `gh` login and SSH keys, and CuliBox sets and strips nothing for GitHub. The choice is per spawn and is never stored in the profile. The first time a Host session fetches a GitHub credential from a binding that cannot push (any git network command: fetch, clone or push), the git helper prints this once per session on stderr:

```text
agentbox: this project's GitHub binding is read only (contents: read), so git push from this Host session fails. CuliBox uses the user's own GitHub login on Host when this machine has one: ask the user to sign in with gh auth login on this machine, outside this session, then start a new session.
```

A broker refusal on Host gets the same pointer. A box never pushes through your login, and its helpers never print this hint.

## What this does and does not protect against

- **The agent can read the token while it runs.** It can run `git credential fill`, read the `gh` child's environment, or call the broker socket itself. The helper design prevents accidental exposure only: the token is not inherited by every child process or MCP server, does not show up in `env` dumps and is not pasted into transcripts. It does not stop a deliberate read.
- The real controls are the one-hour lifetime, the repo and permission scope, the egress lock, the per-mint audit and revocation when the session ends.
- **Workflow files.** GitHub refuses a push that touches `.github/workflows/` unless the token has the Workflows permission. An App token cannot edit `.github/workflows/` (CuliBox does not request Workflows); a PAT can if you granted it. Either way, a pushed branch runs your existing push and pull-request workflows on the agent's code, with whatever secrets those workflows get. Keep secrets in protected environments or branches, or require approval for workflow runs.
- **Residual: exfiltration through `github.com`.** It is open to every bound box, so an agent could push data to a repository it controls, using credentials it brought itself. This is not new and not fixed here.

## Apps that read GitHub

An app can read GitHub through the project's GitHub App. Apps only read. The one app that does so now is the [security patch app](FEATURES.md#security-patch-app), `1patch`.

**On GitHub.** Open the settings of your GitHub App. Under **Repository permissions**, set **Dependabot alerts: Read-only**. The app also needs **Contents: Read-only** and **Metadata: Read-only**, which step 1 above already gives. Then accept the new permission for each owner the App is installed on.

**In CuliBox.** Press **Allow for apps** in the app's dialog or on its card. This lets apps of this project read Dependabot alerts. The sessions of the project do not get them. If the project's `permissions` leave out code or metadata, the press allows those for apps too, and the line in the dialog names them. To take it back, find the line that starts **Apps may also read** in the GitHub part of the project page, press **Remove**, then save the project. Until you save, apps can still read them.

The dialog checks each owner and says which step is missing. Press **Check again** after you changed something on GitHub.

| It says | Press |
|---|---|
| `The GitHub App "main" does not ask for Dependabot alerts yet.` | **Open its settings** |
| `The GitHub App "main" asks for Dependabot alerts. acme has not accepted it yet.` | **Open on GitHub** |
| `The GitHub App "main" is not installed on acme.` | **Install it on GitHub** |
| A line with `GitHub could not be asked now` | **Check again**, later |

Other lines say what is wrong, for example that the App is suspended.

An app reads the repositories of the project's GitHub connection, for the owners that use a GitHub App. It does not use a personal access token, because CuliBox cannot narrow one. What an app is given and for how long: [Security](SECURITY.md#apps-and-their-github-access).
