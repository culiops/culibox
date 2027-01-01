# Install CuliBox

The short version is the [Quick start in the README](../README.md#quick-start). This page has the details: what CuliBox needs, what the installer does, installing a release tarball by hand, building from source, how to tell whether a macOS build is verified, and how to [start over or remove CuliBox](#start-over-or-remove-culibox).

## Requirements

What a release install (the installer or a tarball) needs:

- Linux, or macOS 13+ on Apple Silicon (Intel is untested for the boxed tier).
- Docker Engine. On macOS, `colima` and `docker` instead (`culibox init` offers to install them with `brew`). Not Docker Desktop on Linux. On Linux the docker daemon must run on the same machine and see host files as they are (a local Docker Engine). A VM-backed or remote daemon (for example Docker Desktop for Linux or a remote docker context) is not supported for boxed sessions: CuliBox refuses to start a box there, because it cannot confirm the box got the folder that was checked. `culibox doctor` warns about it in its "docker host files" row before the first boxed session. On Windows, see [Docker Desktop and WSL](#docker-desktop-and-wsl).
- Claude Code (`claude`), signed in with a Claude subscription. Anthropic API keys and Amazon Bedrock are not supported. Other terminal programs can be configured as agents (a shell, for example), but status, usage and reply features are Claude Code only.
- Disk: the box image is about 4 GB. `culibox init` downloads it (on macOS it also creates the box VM).
- [abduco](https://www.brain-dump.org/projects/abduco/). It is required; the daemon will not start without it. Release tarballs and `setup.sh` put it next to `culibox`. CuliBox uses the `abduco` in the same folder as the `culibox` binary first, then one on `PATH` (see `abduco_bin` in [docs/CONFIG.md](CONFIG.md)). Building from source, you install it yourself: see [From source (manual)](#from-source-manual).

### Docker Desktop and WSL

CuliBox runs in a WSL 2 distribution on Windows, but its boxes do not run on Docker Desktop, there or on any other Linux: Docker Desktop's daemon lives in a VM of its own, where CuliBox can neither confirm which folder a box got nor reach the box's network. A box start then says `Docker Desktop is not supported on Linux`. On macOS Docker Desktop does not matter: boxes run in CuliBox's own VM.

To get boxes on WSL, use Docker Engine inside the distribution instead:

1. In Docker Desktop, open **Settings**, **Resources**, **WSL integration**, and turn it off for the distribution CuliBox runs in. Docker Desktop keeps working for Windows and for your other distributions.
2. In the distribution, install [Docker Engine](https://docs.docker.com/engine/install/).
3. Let your user use it:

       sudo usermod -aG docker "$USER"

4. In PowerShell, run `wsl --shutdown`, then open the distribution again.
5. Check that Docker answers, and that it is not Docker Desktop:

       docker info --format '{{.OperatingSystem}}'

6. Run `culibox init` again. It sets the boxes up.

If Docker does not start by itself, the distribution runs without systemd: start it with `sudo service docker start`, or turn systemd on in `/etc/wsl.conf` (see [Microsoft's guide](https://learn.microsoft.com/windows/wsl/systemd)).

If the box image download fails with `error getting credentials`, `~/.docker/config.json` still names Docker Desktop's helper: remove its `"credsStore"` line.

On other Linux systems with Docker Desktop, quit it, run `docker context use default`, and do steps 2 to 6 (sign out and in again instead of step 4).

Until then you can use CuliBox without boxes: answer yes to `Go on without boxes for now?` in `culibox init`. Sessions then start on Host, which is not contained.

## Install with setup.sh

Download the installer from the newest release, read it, run it:

```sh
curl -fsSLO https://github.com/culiops/culibox/releases/latest/download/setup.sh
sh setup.sh
```

Every release attaches `setup.sh`, and its `SHA256SUMS` lists it. To check the file you downloaded, fetch the newest release's `SHA256SUMS` and compare (on macOS, use `shasum -a 256 -c -`):

```sh
curl -fsSLO https://github.com/culiops/culibox/releases/latest/download/SHA256SUMS
grep ' setup.sh$' SHA256SUMS | sha256sum -c -
```

Without `--version`, the installer installs the newest published release, whichever release its own copy came from.

`setup.sh` is a POSIX `sh` script; read it before you run it. It:

- installs a checksum-verified `culibox` into `~/.local/bin`. It never uses `sudo` and installs only under that folder. It downloads and builds in a temporary folder that it removes, and with `--from-source` on macOS it may run `brew install go` after an explicit `y`;
- installs `abduco` next to `culibox` when the release tarball holds one, which is where CuliBox looks first. With `--from-source` it builds the pinned abduco when none is installed and `cc` and `make` are present, and otherwise says how to install it;
- on a first install, runs `culibox init`, a guided setup (its questions are in [What `culibox init` asks](#what-culibox-init-asks)). Every step of `setup.sh` and `culibox init`, so you can do it by hand, is in [docs/MACOS.md](MACOS.md#install);
- on an install that is already set up, does not ask the init questions again. It restarts `culibox service` when it is installed (or prints the line to restart `culibox serve`), runs `culibox box setup` on Linux when Docker is there (it pulls only when the box image is not current, and a pull of the published image or of a `ghcr.io/culiops/culibox` digest is preceded by the network check of its build provenance; on macOS it prints that line instead), and runs `culibox doctor`.

Options: `--version vX.Y.Z`, `--from-source` (build that release instead of downloading a binary), `--prefix DIR` and `--init` (run `culibox init` even on an install that is already set up).

Then start CuliBox:

```sh
culibox serve
```

CuliBox listens on `127.0.0.1:8899` and prints a login URL with a login token. Open it in a browser on the same machine. The token is generated on the first start and kept in `login.token` in the data root; it stays valid across restarts until you delete that file (which makes a new one).

If `culibox: command not found`, `~/.local/bin` is not on your `PATH`: run `~/.local/bin/culibox serve`, and add that folder to your `PATH`.

On another machine, such as a remote server? Forward the port from your laptop with `ssh -L 8899:127.0.0.1:8899 <user>@<host>` (use your `bind_addr` port in place of 8899), then open the same URL there. See [Remote access](REMOTE-ACCESS.md).

### What `culibox init` asks

`culibox init` is a guided first-time setup. It needs a terminal, because it asks questions. Each step prints `== step N/8: <what>` and one result line; a step that stops tells you what to run, and you can run `culibox init` again at any time to continue. On macOS the steps are the same, with the differences in [macOS](MACOS.md#what-culibox-init-does).

| Step | What it asks | Why |
|---|---|---|
| Dependencies | `abduco`, `docker` and `claude` must be on your `PATH` (and `colima` on macOS). On macOS it asks, per missing program, whether to `brew install` it (default No). On Linux it asks nothing: it prints the install commands and stops. | Boxes need Docker, and the agent is Claude Code. Do not start `culibox serve` yet after a stop here: with no config file it runs sessions on your host, not in a box. On Linux it also checks that the Docker daemon is running, that you may use it, and that it can run boxes. With Docker Desktop it cannot, and with Docker's seccomp profile off it cannot once CuliBox has a store (saving your Claude token makes one): init prints how to fix that and asks `Go on without boxes for now? [y/N]`. No stops there. Yes goes on with Host only: the token and box setup steps are skipped, and New session starts on Host (a config that already names a `default_runtime` keeps it). Fix Docker later and run `culibox init` again to get boxes. |
| Data root | Nothing. It creates `~/.local/share/culibox` (or `$CULIBOX_HOME`), mode 0700. | Config, the login token, the store and logs live there. |
| Workspace folder | `Workspace folder:`. Give one project folder. If it is a git repo, boxed sessions work on a private copy: your files and checked-out branch are not touched, and the agent's work comes back as `box/<branch>` branches. Any other folder is shared read/write: the agent can change everything in it, and nothing outside it. If the folder is not a repo but holds git repos, init warns that those repos can never get a private copy once a box runs on it (see [CLONE-MODE.md](CLONE-MODE.md#a-git-repo-boxes-as-a-private-copy), "A folder boxed in place before it was a repo") and asks `Use this folder anyway? [y/N]`. Answering No asks for the folder again, so you can give one repo. On a fresh install (no config file yet) there is no folder to guess, so it also says `No project yet? Press Enter to start at Desk`, with the path (`~/culibox`): an empty answer makes [Desk](FEATURES.md#run-and-steer), a folder CuliBox owns for notes and the user guides, and makes it the default folder for New session. Init makes Desk whether you give a project or not, and prints where. If that path already holds a folder CuliBox did not make, init says why, goes on without Desk and asks for a project folder as before; the Desk button then offers another folder. With a config file already there, Enter keeps its `default_cwd` and init does not make Desk: the first click on the Desk button does. | This is only the default for New session. You can pick other folders later. It cannot be your home folder or CuliBox's own folders. |
| VM size (macOS only) | CPUs and RAM for the box VM. Enter accepts the proposal. | The box VM runs the boxes on a Mac. |
| Config | Shows the config it will write and asks you to confirm. | `default_runtime: box` makes boxes the default. With no config file, sessions run on the uncontained host tier. The config is on disk before the token step, so stopping later keeps your workspace answer. |
| Claude token | `Set up a Claude token for boxes now? [Y/n]`. No means no store and no token, and init goes on. Yes: on Linux, a passphrase for the encrypted store; then `claude setup-token` opens a browser to sign in, and you paste the token (input hidden). Sign in with the Claude account you use in your terminal. No browser, for example over SSH? Answer n there, run `claude setup-token` on a machine with a browser, and paste the token. On macOS the store's key is kept in your Keychain, so there is no passphrase. | Boxes never get your personal Claude login. They need their own token, which init saves on the `default` account. Sessions on Host keep your own login; they use this token only when that login has ended. When Claude refuses a login that it still calls usable, the session's card offers **Use the saved token**. On Linux you type the passphrase again after a reboot or after 7 days by default (`store.unlock_ttl`; use `culibox store unlock`, or Unlock in the web page); until then boxes that use the token do not start. Agents in boxes cannot read the store. If you skip, a boxed `claude` asks you to log in inside each box; add a token later with `culibox init`, or in Settings, Agent accounts, **Set up a token for boxes** on the `default` row. An install that still has a `claude-box` account keeps the token there, and `claude` sessions on Host use it too, until you [combine it](UPGRADING.md#one-account-default-holds-the-box-token) with `default`. |
| Box setup | Only if the box is already set up: `Run box setup again?` On macOS, whether to apply the workspace to the box VM. | The first run downloads the box image (about 4 GB). On macOS it also creates the VM, and shares `~/box-clones`, where private copies of git repos go, with the VM read & write. |
| Doctor and login URL | Nothing. | Runs `culibox doctor`. When init will exit 0, it then asks `Run CuliBox as a service, so it starts when you log in and keeps running? [y/N]` (not asked when the unit is already installed); yes runs `culibox service install`, and a refusal is printed and init goes on. On Linux, once the service is installed and linger is off, it asks `Turn on linger for <user> now (runs loginctl enable-linger <user>; it may ask for your password)? [y/N]`. Then it prints how to start CuliBox (the full path when the folder is not on your `PATH`; with the service installed, `CuliBox runs as a service now` instead) and the login URL. While the bind is loopback it also prints the `ssh -L` line for opening the page from another machine. |

## Install from a release tarball

Each release on the [Releases page](https://github.com/culiops/culibox/releases) has a tarball for Linux and for macOS, each for amd64 and arm64, and a `SHA256SUMS` file. A tarball holds `culibox`, `abduco`, `LICENSE`, `LICENSE.abduco` (abduco's licence) and `README.md`. It does not include Docker; see [Requirements](#requirements). Keep `abduco` in the same folder as `culibox`: CuliBox uses it from there when neither the file nor its folder can be changed by another account (see `abduco_bin` in [docs/CONFIG.md](CONFIG.md)). To build from source instead, use [From source (manual)](#from-source-manual). The [setup.sh installer](#install-with-setupsh) does the download and the check below for you.

On Linux (use `arm64` on an ARM machine, and set `VERSION` to the newest number on the [Releases page](https://github.com/culiops/culibox/releases), without the leading `v`):

```sh
VERSION=X.Y.Z
OS=linux
ARCH=amd64
base=https://github.com/culiops/culibox/releases/download/v$VERSION
curl -fsSLO "$base/culibox_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSLO "$base/SHA256SUMS"
grep "culibox_${VERSION}_${OS}_${ARCH}.tar.gz" SHA256SUMS | sha256sum -c -
mkdir culibox && tar -xzf "culibox_${VERSION}_${OS}_${ARCH}.tar.gz" -C culibox
cd culibox
./culibox version
```

On macOS, set `OS=darwin` (`ARCH=arm64` on Apple Silicon) and check with `shasum` instead:

```sh
grep "culibox_${VERSION}_${OS}_${ARCH}.tar.gz" SHA256SUMS | shasum -a 256 -c -
```

The check must print `OK` for your tarball. `version` prints `culibox v<version> (<commit>)`.

**macOS binaries are unsigned.** A file downloaded with `curl` is not quarantined and runs as it is. A file downloaded in a browser is quarantined, and the flag can carry over to the files you extract from it. Remove it from both programs before the first run, since culibox runs `abduco` too (for a file without the flag, `xattr` prints a `No such xattr` error and still clears the other):

```sh
xattr -d com.apple.quarantine culibox abduco
```

**Is the macOS build verified?** Every release's notes end with a Platform status block. The Linux lines say the build was tested in CI, with a link to the run. The macOS lines say one of these:

- `⚠️ NOT yet verified on macOS`: nobody has checked these files on a Mac yet.
- `✅ verified on macOS ...`: the exact published files were checked on a Mac. The line gives the macOS version, the chip and the date.
- `⚠️ automated checks passed, manual checks not run`, or `⚠️ automated checks incomplete`: only part of the check ran.
- `❌ failed: ...`: a check failed. Do not use that build.

Releases are checked on a Mac in batches, so a new release usually starts as not verified. The block's last line, "Last macOS-verified release", names the newest verified release at the time this release was cut. It is not updated afterwards, so check the Releases page to see whether a newer release has been verified since. If you want a verified macOS build, pick the newest release marked ✅. The amd64 build is checked on an Apple Silicon Mac under Rosetta 2, not on Intel hardware. How the check works is in [docs/MACOS.md](MACOS.md#release-verification).

## From source (manual)

This is what `setup.sh --from-source` and `culibox init` do for you.

You need Go 1.27.5 or newer (see `go.mod`) to build. Node.js is needed only to run the browser-side tests in development.

**1. Build.** Build into `~/.local/bin`, not into the source folder: a folder that holds a program CuliBox runs can only be shared with the box VM read-only.

```sh
git clone https://github.com/culiops/culibox.git
cd culibox
mkdir -p ~/.local/bin
go build -ldflags "-X main.version=$(scripts/version.sh)" -o ~/.local/bin/culibox ./cmd/culibox
```

Then install abduco, which the daemon needs to start. Your package manager's `abduco` works where there is one (`brew install abduco` on macOS). Or build the version CuliBox pins, from its checksum-verified source, next to `culibox` (it needs `curl`, `tar`, `cc` and `make`):

```sh
scripts/ci/install-abduco.sh ~/.local
culibox doctor
```

That leaves `~/.local/bin/abduco`, in the folder CuliBox looks in first, and `doctor` names the abduco it found.

Add `~/.local/bin` to your `PATH` if it is not there. Releases are `vX.Y.Z` git tags. `scripts/version.sh` prints the checkout's version (`v0.1.0`, or `v0.1.0-3-g<sha>` for 3 commits past the tag). The header shows it, and the About tab and `culibox bug-report` name it. A build without the flag works but shows no version.

**2. Optional: try it without a box (not contained: the agent runs as you).** With no config file, CuliBox runs one `claude` agent on the **host** tier (not contained):

```sh
culibox serve
```

It prints a login URL with a login token. Open it in a browser on the same machine. The token is kept in `login.token` in the data root and stays valid until you delete the file.

Opening it from another machine: `ssh -L 8899:127.0.0.1:8899 <user>@<host>`, then the same URL (see [Remote access](REMOTE-ACCESS.md)).

**3. Turn on boxes.** Get the box image (on macOS this also creates the VM; see [docs/MACOS.md](MACOS.md)):

```sh
culibox box setup
```

A release binary (from the Releases page or `setup.sh`) carries the digest of the published box image, `ghcr.io/culiops/culibox@sha256:...`, built from the same Dockerfile as the binary. With no `box_image` in your config, `box setup` (and `culibox init`, which runs it) pulls that digest for your Docker daemon's architecture (linux/amd64 or linux/arm64; on macOS, into CuliBox's box VM) and tags it `culiops/culibox:base`. On a Mac, one measured pull took about 39 s against 360 s for a local build (#238). Nothing is pulled, and nothing is checked, when `culiops/culibox:base` is already there, native and built from this binary's Dockerfile. When the name is missing or out of date, `box setup` first checks that GitHub holds build provenance for the published digest from the box-image workflow on `main` ([Build provenance](BOX-IMAGE.md#build-provenance)). It does this before it pulls the image, and also before it re-tags one that is already in the store, so this step needs the network (`api.github.com` and `tuf-repo-cdn.sigstore.dev`), not just the pull. A failed check fails `box setup` and never falls back to a local build: the `FAIL image:` line names the step to take. To go ahead without the check for one run, use `culibox box setup -allow-unverified-image` (or `culibox init -allow-unverified-image`): it prints a `WARN image:` line, and the image stays unchecked until it is pulled again without the flag. After a pull, `box setup` prints `pin this instance: set "box_image": "<ref>" in its config`: pinning keeps that exact image across upgrades.

A failed provenance check is not a pull failure and never builds locally: offline, or with `api.github.com` or `tuf-repo-cdn.sigstore.dev` blocked, `box setup` ends in `FAIL image: could not check the image's build provenance: <host> did not answer; …` when the default image is missing or out of date. To build locally instead of checking, use `culibox box setup -rebuild` or set `"box_image": "culiops/culibox:base"` (see below); the build downloads the pinned tools from their sources, so it needs the network too. If the pull itself fails (the registry is down, `ghcr.io` is blocked, or a TLS-intercepting proxy the Docker daemon does not trust), or the pulled image does not fit (another architecture or Dockerfile), `box setup` prints `WARN image: could not use the published image <ref>: <reason>; building it here instead (this takes several minutes)` and builds locally. A build from source (`go build`, without the release flags) carries no digest and always builds locally. `culibox box setup -rebuild` builds the image locally even when it is current, and never pulls. To always build on one instance, set `"box_image": "culiops/culibox:base"`: an explicit `box_image` is never replaced by the published image, and any explicit value (a dated tag, a digest, a registry ref) behaves as it did before, except that a `ghcr.io/culiops/culibox` digest is checked for build provenance before it is pulled.

`box setup` tags every local build with its date (for example `culiops/culibox:2026-10-18`) and prints how to pin it. To pull a particular published image instead, set `"box_image": "ghcr.io/culiops/culibox@sha256:<digest>"` (the digest is in the CI job summary, or from `docker buildx imagetools inspect ghcr.io/culiops/culibox:base`) and run `box setup`: it pulls the image for your daemon's architecture and never builds it. Pin by digest, never by `:base`. A digest of `ghcr.io/culiops/culibox` is checked for build provenance before it is pulled, like the published default; an image published before #356 has none, so pin a newer digest (or use `-allow-unverified-image` for one run). A tag, or a digest of another repository, is not checked.

After a successful `box setup` it also removes old box images that are safe to lose (each is about 4 GB). What it keeps, what it lists and how to opt out are in [Maintenance](#maintenance).

Then put this in `~/.local/share/culibox/config.json` and run `culibox serve` again:

```json
{
  "bind_addr": "127.0.0.1:8899",
  "default_cwd": "/path/to/projects",
  "default_runtime": "box",
  "agents": [
    { "name": "claude", "bin": "claude" }
  ]
}
```

Open `http://127.0.0.1:8899` (use the printed login URL the first time). Sessions are boxed unless a profile says `"runtime": "host"`. The workspace folder must not be your home directory, because a box mounts the whole workspace. Claude Code needs a login inside the box: create a long-lived token with `claude setup-token` and paste it in Settings → Agent accounts, **Set up a token for boxes** on the `default` row. For another account's token, add a named account, paste it on its row, then choose that account on the claude profile (Settings → Profiles), or add `"account": "<name>"` to the claude agent in `config.json` (see [Features](FEATURES.md); `culibox init` offers to set up the token on `default`).

Every key is in [Configuration](CONFIG.md); [config.example.json](../config.example.json) is a fuller example. Only one CuliBox can serve a data root at a time.

## Run as a service

`culibox serve` runs in the foreground. To keep CuliBox running without a terminal, and start it again after a reboot, install it as a service of your own user (opt-in; nothing needs `sudo`). `culibox init` offers this in its last step; or run:

    culibox service install
    culibox service status
    culibox service restart
    culibox service uninstall

`install` writes the unit and starts it. `status` says whether it is installed and running and which binary it runs (exit 0 = running, 3 = not, 1 = could not tell). `restart` runs the culibox now on disk again without rewriting the unit (exit 0 = restarted, 3 = not installed, 1 = failed). `uninstall` stops it and removes the unit.

On Linux this is a `systemd --user` unit, `~/.config/systemd/user/culibox-serve.service` (under your user manager's `XDG_CONFIG_HOME` when it has one); on macOS a LaunchAgent, `~/Library/LaunchAgents/dev.culiops.culibox.plist` (see [MACOS.md](MACOS.md#run)). Pass the same `-config <path>` you give `culibox serve`, if any.

- **What it runs.** The `culibox` you ran `install` with, as `culibox serve -service` (plus `-config <absolute path>` when you gave one), with the `PATH`, locale (`LANG`, `LC_ALL`, `LC_CTYPE`), `CULIBOX_HOME` and an absolute `XDG_CONFIG_HOME` of the shell you ran it from (the last two written empty when unset, so the service resolves the same config as `install` did), so the service finds docker, git and claude where your shell does. Nothing else from your environment, and never a secret.
- **Loopback only, at every start.** With `-service`, serve refuses to start when `bind_addr` is not loopback or `password_env` is set, and neither systemd nor launchd restarts it after that refusal. So editing `bind_addr` to a network address later stops the service at its next start instead of exposing it; the reason is in the log.
- **When install refuses.** systemd is older than 240 or `systemctl --user` cannot reach your user manager; `bind_addr` is not loopback (`127.0.0.1`, `::1`, `localhost`); `password_env` is set (the service has no way to get the password, so use the login token); a CuliBox is already serving that data root or port (stop it; its sessions survive); the data root is still the old `~/.local/share/agent-box` and the next `culibox serve` would move it (run `culibox serve` once so it moves the root). A root that serve does not move is installed as it is: one named by `CULIBOX_HOME`/`AGENT_BOX_HOME`, or, on a Mac, one that holds the box VM's `vm` folder (it stays while that folder is there; `box setup -recreate` keeps it); `data_dir` is a relative path; the binary is a temporary `go run` build; or a file it did not write is already at the unit's path. It warns about each `static_tokens` entry that reads an env var, because the service will not have it; keep those values in the [store](STORE.md) instead.
- **Logs** go to `service.log` in the data root, which also holds the login URL printed at start; `install` creates it readable by you only (`0600`). `install` waits two seconds and fails, pointing at the log, when the service did not stay up. Open `http://127.0.0.1:8899/login` (your `bind_addr`) and paste the token from `login.token` in the data root.
- **Sessions survive** a stop, a restart and `uninstall`; the next start reattaches them. They do not survive a machine restart, and on Linux not logging out unless lingering is on (next point). After a machine restart, each session that was still running comes back as a stopped row; unlock the [store](STORE.md) first on Linux, then use **Reopen all**.
- **After you replace the binary** (move the new file into place, never `cp` it over the running one; see [Upgrading](UPGRADING.md#how-to-upgrade)), run `culibox service restart`: it starts the service again on the new program and leaves the unit file as it is. It refuses, and says so, when the unit runs a different `culibox` than the one you ran. **After you change `PATH`** (or move the binary), run `culibox service install` again: it rewrites the unit and restarts the service. `status` and `doctor` say when the unit runs a different binary.
- **Linux: logging out.** A `systemd --user` service stops when your last login session ends, and starts at your next login. Its running agent sessions are killed then too, because they run under your user manager, which stops with it (a `culibox serve` you started yourself in a terminal does not have this problem with systemd's default `KillUserProcesses=no`). To keep the service and its sessions running after logout, and start it at boot, enable lingering once: `loginctl enable-linger $USER` (it may ask for an admin password). `install`, `status` and `doctor` say whether it is on. `culibox init` offers to turn it on after installing the service, and runs `loginctl enable-linger` only when you answer yes; nothing else runs it for you. Without lingering, the sessions that logout killed come back as stopped rows when the service starts at your next login; reopen them from the banner. If the store is locked then, unlock it first (see [STORE](STORE.md)).
- **Uninstall** removes only the unit file, and only if CuliBox wrote it (it looks for a marker line and never follows a symlink). It keeps `service.log` and everything else in the data root. To remove the rest as well, see [Start over or remove CuliBox](#start-over-or-remove-culibox).
- `culibox doctor` has a `service` row: not installed, installed and running, or what is wrong.

## Maintenance

After a successful `box setup`, it removes the old box images that are safe to lose, since each image is about 4 GB and an upgrade used to leave the previous one behind for good. By default that is only (a) an image a registry can supply again (named only under `ghcr.io/culiops/culibox` or the older `ghcr.io/culiops/agent-box`, with a registry digest: the worst case is a `box setup` pull), and (b) the one image this `box setup` orphaned, the one the configured name pointed at before the pull or build moved it (the `:base` upgrade leak). Exception to know about: (b) is usually a local build and still carries the dated tag its own build gave it, the one an earlier `box setup` told you to pin. It is removed all the same, and the output says so. If another CuliBox on this Docker is pinned to that tag from a config `box setup` cannot see (its own `CULIBOX_HOME` or `-config`) and has no box running, it loses the image, and needs `culibox box setup -rebuild` and its `box_image` updated to the new dated tag. `-no-prune` is the opt-out. Every other unused box image built here cannot be pulled again, and another CuliBox on this Docker may pin it (boxes are removed when idle, so "no container" is the normal state of another instance, and `box setup` cannot see a config kept at another path). So it is listed with its size and a `docker image rm` line (on macOS the line carries the box VM's `--host` and `--config`, quoted for the shell), and `culibox box setup -prune-local` removes ALL the listed images. `-no-prune` keeps everything. Always kept, in every mode: the image(s) this setup just made (also the new dated tag a `-rebuild` builds on a pinned instance), every image a container uses (running or stopped), every image a `box_image` pins in a config it can see (this instance's, the two default data roots', the `~/.config` ones), whatever is tagged `culiops/culibox:base` or the older `culiops/agent-box:base` (what an instance with no `box_image`, or a CuliBox from before the rename, runs), and an image that a saved upgrade backup's config pins as a dated tag or `:base` (a rollback that restores the backup needs it; it can only be built here). Images kept only for a default name or a backup are listed with their size and the command that frees them. A `box_image` in another config that is not a valid image reference is skipped with a warning. A box image is one that carries CuliBox's Dockerfile label and is named only under `culiops/culibox`, `culiops/agent-box` or their `ghcr.io` forms; anything else, such as an image you built from the box image, is never touched. The output names each removed image and the bytes freed (an upper bound: layers a kept image shares stay), and a failed removal is a warning, never a failed setup. Docker's build cache is not touched: it is shared with your other projects (`docker builder prune` clears it).

## Free disk space

Settings › Health shows which disk is short and what CuliBox stores on it. A disk is **low** under 10 % free (never under 5 GiB, never more than 20 GiB), and a full one stops the store, the audit log and running sessions. These free space; read what each removes first.

`culibox box setup`, with or without `-prune-local`, first pulls or builds the current image when it is missing or old (about 4 GB), and removes old images only after that succeeded. When the disk has no room for that, start with these, which need none:

- `docker builder prune` (Linux) clears Docker's unused build cache. It is **not only CuliBox's**: every project on this machine loses its cache, and the next builds are slower. CuliBox never runs it.
- `docker image rm` of a box image you no longer need. CuliBox removes idle boxes, so the image it needs looks unused to Docker too: keep `culiops/culibox:base` and the image `box_image` names. The lines an earlier `culibox box setup` printed under `unused local box image(s)` leave both out (another CuliBox on this Docker may still pin one of those). On a Mac, use the printed line: it points at the box VM's Docker.
- **Forget** on a kept box folder deletes that folder's kept files for good. It is on a desktop only: in the project view, or on the Came home page for a project with a private copy.
- **Old upgrade backups** are in `<data root>/backups/` ([what they hold](UPGRADING.md#the-automatic-backup)). CuliBox prunes them itself; deleting one by hand means you cannot restore it.

Then let box setup remove the old images:

- `culibox box setup` pulls or builds the box image when it has to, then removes old box images a registry can supply again and the image it replaced ([Maintenance](#maintenance) says which). It lists the other unused images built here with the `docker image rm` line for each.
- `culibox box setup -prune-local` also removes **all** the listed images built here. Nothing can pull them again, and another CuliBox on this Docker may pin one; that instance then has to build its image again.

Do not delete other folders under the data root by hand: they hold your conversations, credentials and box homes. To delete everything, follow the steps below in order.

## Start over or remove CuliBox

CuliBox has no uninstall or reset command, on purpose: nothing in it deletes your conversations or your store for you. This is the manual way, in an order that does not lose work by accident. It covers two goals:

- **Start over.** Keep the `culibox` program and the box images, delete everything else CuliBox stored on this computer, then run `culibox init` again. Do steps 0 to 6; in step 4, stop after the containers and the network.
- **Remove CuliBox.** Do steps 0 to 7, including the images in step 4.

What you applied in AWS for apps that run without a sign-in is not on this computer. Only step 0 removes it.

This page is the Linux procedure. On a Mac the order is the same, but the box VM, the Keychain item, the LaunchAgent and the socket folder are different: follow [Start over or remove CuliBox (macOS)](MACOS.md#start-over-or-remove-culibox-macos). Upgrading and going back one version is a different job: see [UPGRADING.md](UPGRADING.md).

### More than one CuliBox on this machine

An instance is one data folder plus the config it reads, and you can have several. Removing one must leave the others whole, so read this before you set any variable below. The rules, stated once:

- **Which instance you are removing** depends on how you start it:
  - *Default:* plain `culibox serve`, with no `CULIBOX_HOME`, no `AGENT_BOX_HOME` (the older name, still honoured) and no `-config`. Its data root is `~/.local/share/culibox`, or on an install from the agent-box days that has no such folder, the real folder `~/.local/share/agent-box`. It reads `~/.config/culibox/config.json` or `~/.config/agent-box/config.json` when the data root holds no `config.json`.
  - *Env root:* `CULIBOX_HOME` or `AGENT_BOX_HOME` is set. That folder is the data root, always, even when `~/.local/share/agent-box` or `~/.local/share/culibox` is a real folder: those belong to another instance, so never touch them. The `~/.config` config files are not read.
  - *`-config FILE`:* that file is the config and the `~/.config` files are not read. Without `data_dir` in the file the state goes to the data root, which is then the default (or env) instance's folder, so a second instance must set `data_dir`; the folder in `data_dir` is the whole instance.
- **Belongs to one instance, remove only yours:** its data folder and everything in it, its config file, its Docker containers and network (see the next point), and on a Mac its VM, socket folder and Keychain items.
- **Shared, remove only with the last instance, or after checking:** the service unit (one per user, with a fixed name; it runs whichever instance installed it, so open the unit file and check that the `CULIBOX_HOME` and `-config` it names are the instance you are removing before you uninstall it), the two `~/.config` config files, the binaries, and the box images. Docker tells instances apart only by `env_label`: two instances without different `env_label` values share the label `default`, so step 4 would remove the other one's boxes too and end its sessions. End the other instance's sessions first, or skip step 4.
- **Every `culibox` command in the steps** must run the way you start that instance: with its `CULIBOX_HOME` or `AGENT_BOX_HOME` in the environment, and with its `-config FILE` after the subcommand (`culibox store lock -config FILE`, `culibox doctor -config FILE`, `culibox service uninstall -config FILE`, `culibox clone fetch -config FILE PROFILE BRANCH`). Without them the command acts on the default instance, or on whichever instance the `CULIBOX_HOME` already exported in your shell names; for the default instance run `unset CULIBOX_HOME AGENT_BOX_HOME` first.

### What you lose, and what to copy first

Deleting the data folder (step 6) removes, for good:

- **Conversations of boxed sessions** (`boxstate/`). CuliBox never removes these by itself, and a copy elsewhere is the only copy you will have.
- **The encrypted store**, with every token in it. CuliBox cannot print a value back, so if you want a token again, keep it somewhere else first or make a new one (`claude setup-token`). Agent accounts' Claude logins and transcripts (`accounts/`) go with it.
- **Your setup:** `config.json`, `profiles.json`, `desk.json` (where Desk is and which profile the Desk button starts), `credentials.json` (AWS connections, GitHub Apps, static tokens), `accounts.json`, `personal-account.json`, `servers.json` and `status-tokens.json` (your [other servers](CONFIG.md#other-servers) and the links to this one), the login token and signing keys (every browser is signed out and every device token stops working), the audit log (`audit.db`), the usage numbers and the upgrade backups (`backups/`, which hold old copies of the secrets).
- **The box images** (about 4 GB each), when you remove CuliBox. A start over keeps them.

To keep something, copy it to a folder outside the data folder first, while CuliBox is stopped (step 3): `config.json`, `profiles.json`, `credentials.json` (it names your connections; keep it private), `boxstate/.conversations/`, `audit.db` (with its `-wal` and `-shm` files when they exist). A copied `config.json` can be put back after `culibox init`, but nothing promises that an older file suits a newer build.

Not touched by any step below: your workspaces and repos, Desk (below), `~/.claude`, and every Docker object that CuliBox did not label (your own containers, images, networks and volumes).

### Where CuliBox keeps things

Two folders matter. The **data folder** `<R>` holds the state: `data_dir` from `config.json` when set, otherwise the data root. The **data root** `<ROOT>` is the folder named in the rules above (`CULIBOX_HOME`, `AGENT_BOX_HOME` or the default). `config.json` is read from the data root (or the `~/.config` fallbacks, or the `-config` file) even when `data_dir` points elsewhere, so with `data_dir` set and no `-config` the two are different folders and both are CuliBox's. `~/.local/share/agent-box` may also be a link that a move left to the new folder (see [From agent-box](UPGRADING.md#from-agent-box)). `culibox doctor` shows which folder is in use.

| What | Where (Linux) | Step |
|---|---|---|
| Clone-mode copies | Each clone profile's folder (`default_cwd`; by default `~/box-clones/<profile>`). Not inside the data folder. `<R>/clone-dirs` records folders CuliBox tried to use as a copy, which can include a folder of yours that it refused (see step 1). | 1, 6 |
| Service | `~/.config/systemd/user/culibox-serve.service` (under `$XDG_CONFIG_HOME` when your user manager has one) | 3 |
| Box containers | Named `ab-box-<hex>`, labelled `io.culiops.agent-box.instance=<instance>` (`<instance>` is `env_label` from `config.json`, else `default`) and `io.culiops.agent-box.workspace` | 4 |
| Helper containers | Short-lived (`--rm`), so only a crash leaves one: labels `io.culiops.agent-box.gitstatus`, `.clonefetch`, `.clonerefresh`, `.clonelist` (the clone ones carry the instance as the value) and `io.culiops.agent-box.ca-scratch` | 4 |
| Egress network (macOS; on Linux only after an upgrade from a CuliBox that used one, until its last box ends) | `agentbox-egress-<instance>` (characters outside letters, digits, `_`, `.` and `-` in the instance become `-`), labelled `io.culiops.agent-box.instance=<instance>` | 4 |
| Box images | `culiops/culibox` (`:base` and dated tags), the older `culiops/agent-box:base`, and the `ghcr.io` forms of both; every one carries the label `io.culiops.agent-box.dockerfile` | 4 |
| Store key | Wrapped by your passphrase in `<R>/store/identity.age`. Only the unlocked copy lives outside: a kernel keyring entry named `agent-box:store:<hash>`, gone at a reboot or after `store.unlock_ttl` (7 days by default). | 5, 6 |
| Desk | `~/culibox` for the default instance, `~/culibox-<8 hex characters>` for any instance started with `CULIBOX_HOME` or `-config`, or the folder `<R>/desk.json` names. It is your notes folder, not CuliBox's state: no step deletes it. Only its record, `desk.json`, is in `<R>` | none |
| Config | `config.json` in the data root; for the default instance also `~/.config/culibox/config.json` and `~/.config/agent-box/config.json` (under an absolute `$XDG_CONFIG_HOME` when set); or the `-config` file | 6 |
| State | In `<R>`: sessions and their records, `boxstate/`, `accounts/`, `store/`, `audit.db`, `backups/`, `apps/`, `unattended/`, `service.log`, the abduco socket folder `abduco/`, the clone records, caches | 6 |
| Binaries | `~/.local/bin/culibox`, `culibox.prev`, `abduco`, `abduco.prev` (or the `--prefix` you gave `setup.sh`) | 7 |

If `config.json` sets `profiles_path`, `abduco_socket_dir` or `analytics.db_path`, those files and folders are CuliBox's too and can sit outside `<R>`; read the config before you delete it.

**Desk.** Desk is the folder the Desk button starts a session in. CuliBox made it, but what is in it is your notes and what agents wrote there, so CuliBox never deletes it, and neither a start over nor a removal does. Its guides folder, `guides/`, only holds a copy of these docs. Delete the whole folder yourself when you want it gone. `desk.json` is in the data folder and goes with it in step 6. After that, CuliBox no longer knows the folder is its own. A fresh `culibox init` then finds `~/culibox` and refuses to take it over: it says so and asks for a project folder, and the Desk button offers another path. Move or delete the old Desk folder before you start over if you want a new Desk at the same path.

### The steps

Apply the rules above to every `culibox` command below. The shell commands are written for `sh`, `bash` and `zsh`. Paste them without adding comments: `zsh` as a Mac sets it up does not treat a trailing `#` as a comment, so a pasted note can run as part of the command. Every command that deletes or changes something names its variable as `"${R:?}"` (or `ROOT`, `RP`, `ROOTP`, `U`, `XDG`), which stops that one command when the variable is unset or empty; this works in `sh`, `bash` and `zsh` (measured: in a script they stop the shell). When one fails in a pasted block, `zsh` with bracketed paste, which macOS Terminal and iTerm2 turn on by default, skips the rest of the pasted block, and `bash` skips only that line: fix the variable and paste the block again.

Set `R` (the data folder) and `ROOT` (the data root) once, from the rules above:

- **Default instance:** first run `unset CULIBOX_HOME AGENT_BOX_HOME` in the shell you use for these steps, so that no `culibox` command acts on an instance you keep. `ROOT` is `$HOME/.local/share/agent-box` when that path exists and `$HOME/.local/share/culibox` does not exist, is an empty real folder, or is the same folder as `agent-box` under another name (for example a link to it). The one exception is the link a move leaves: when `agent-box` is a link to the real folder `culibox`, `ROOT` is `culibox`. In every other case `ROOT` is `$HOME/.local/share/culibox`. `R` is the same folder unless `config.json` sets `data_dir`, and then it is that folder. The `data dir` row of `culibox doctor` (run with the variables unset) prints `R`; with no `data_dir`, trust it over this rule if they differ. The row is missing when the config fails to load.
- **Env root:** `ROOT` is your `CULIBOX_HOME` (or `AGENT_BOX_HOME`) folder. `R` is the same unless `config.json` sets `data_dir`. Skip the link and `~/.config` commands in step 6.
- **`-config FILE`:** `R` is the `data_dir` in the file, and `ROOT` is the same folder (`ROOT="$R"`), because the data root is not part of this instance. Skip the link and `~/.config` commands in step 6 and delete the config file yourself.
- **`-config FILE` with no `data_dir`:** this is not an instance of its own. Its state is in the default (or env) instance's data root, shared with that instance, so the steps below would delete that instance's data too. Remove only its service (step 3, with `-config FILE`, if the service runs it) and the file (`rm -f -- FILE`), and stop there. To delete the data as well, remove the instance whose data root it uses, by the rules above.

For example, the default instance with no `data_dir`:

    R="$HOME/.local/share/culibox"
    ROOT="$R"
    ls -ld "${R:?}" "${ROOT:?}"

Check that what `ls` prints is the instance you mean to remove, and not one you keep.

**0. Only if you let apps run without a sign-in: turn that off first, while CuliBox still runs.** In Settings, Credentials, press *Turn off* on each connection whose line reads "Runs without you:" and anything but "off", and on each setup listed there that no connection shows. If it says the key may still exist, disable the trust anchor in AWS. Then, in the folder of each file you applied, run `AWS_PROFILE=my-profile terraform destroy`, with your own AWS profile for that account (see [Apps that run without a sign-in](AWS.md#apps-that-run-without-a-sign-in)). Without this, AWS goes on trusting CuliBox's certificate for up to two years, with no CuliBox left to tell you.

**1. Bring clone-mode work home. Do this first: a private copy can hold work that never reached your repo.** A box works in a copy of your repo, and only committed branches come home as `box/<branch>`. Uncommitted and untracked files never do, and a branch can be "not home" for a reason. The copy's project page (Settings › Projects) and the session row show "N branches not home" and how many files are not committed. For each branch that is not home, press **Bring work home now**, or run `culibox clone fetch <profile> <branch>` (see [Clone mode](CLONE-MODE.md#bringing-code-home)). For uncommitted files, start a session in the copy and ask the agent to commit them to a branch, then bring that branch home; or copy the files out by hand (check that each is a regular file, not a link a box planted). Do not run `git` or other tools inside a copy yourself: a box may have written hooks there.

Know which folders are copies before you delete anything. `cat "${R:?}/clone-dirs"` lists the folders CuliBox recorded, but CuliBox writes a folder there before it makes the copy, and keeps it listed when it refuses an existing folder that is not a copy. So the list can hold a folder you made yourself. Never delete the listed folders as a set. Delete a folder (step 6) only when it is the copy shown on a clone profile's page, whose origin is that profile's `clone_of`. After the data folder is gone, nothing remembers that a box wrote in a copy. The `box/<branch>` branches in your own repo stay; they are yours.

**2. End every session.** Sessions survive a stop of CuliBox, including `service uninstall`, so end them yourself: in the web page, open each session's `⋯` menu and choose **End session…**. A folder that a box ran in place keeps whatever the box wrote there; nothing below cleans your workspaces.

**3. Stop CuliBox and remove the service.** Only if the service runs the instance you are removing (see the rules above):

    culibox service uninstall

It stops the service and removes the unit (only a unit CuliBox wrote). If you start CuliBox by hand, press Ctrl-C in its terminal. `culibox service status` exits 3 when there is no service, even while a `culibox serve` you started by hand still runs, so check the processes instead:

    pgrep -u "$(id -u)" -a -x culibox
    pgrep -u "$(id -u)" -x abduco

Both should print nothing for your instance. Read what follows `culibox` on each line. `culibox serve`, or `culibox` with only flags, is a CuliBox still running (check that it is not one you keep, then stop it). `culibox host-helper …` is not: it belongs to an open Host session (an `agentbox-env` command, a `gh` call, a token MCP server), so go back to step 2 and end that session. Any other word, such as `box setup`, `clone fetch` or `upgrade`, is a command still at work: let it finish. An `abduco` line is a session still alive (go back to step 2); another instance's sessions and another program of yours called `abduco` also show up. If the `culibox` binary is already gone, do what `uninstall` does by hand, again only for your instance's service. The unit file is under your systemd user manager's `XDG_CONFIG_HOME` when it has one, which can differ from your shell's, so ask systemd where it is, and check that the path printed ends in `systemd/user/culibox-serve.service`:

    U="$(systemctl --user show -p FragmentPath --value culibox-serve.service)"
    ls -l -- "${U:?}"

If `U` comes out empty (systemd never loaded the unit, or your user manager cannot be reached), the file is `culibox-serve.service` in `~/.config/systemd/user/` or in `$XDG_CONFIG_HOME/systemd/user/`: set `U` to its full path. Then:

    systemctl --user disable --now culibox-serve.service
    rm -- "${U:?}"
    systemctl --user daemon-reload

Lingering (`loginctl enable-linger`) is a setting you made yourself, or that you let `culibox init` turn on by answering yes; CuliBox never turns it on otherwise. If nothing else needs lingering, turn it off with `loginctl disable-linger $USER`. CuliBox is stopped now, so this is the moment to copy what you want to keep (see above).

**4. Remove the box containers and network, and for a full removal the images.** Skip this if you have no Docker or never ran a box. Use CuliBox's labels and names, never `docker system prune`. Use `default` as the instance, or your `env_label` if you set one; an instance with another label is left alone, one with the same label is not (see the rules above). List first:

    docker ps -a --filter label=io.culiops.agent-box.instance=default --format '{{.Names}}  {{.Status}}'

Remove each listed name (`docker rm -f` ends any process still in a box):

    docker rm -f NAME

Then the leftover helper containers (normally none; they run with `--rm`, so only a crash leaves one) and the network, when there is one. List the helpers by their labels, only those that are not running (a running helper may belong to another instance; the clone and `ca-scratch` labels carry the instance as their value), and remove any that is left with `docker rm -f NAME`. The network's name is `agentbox-egress-` plus the instance, with odd characters turned into `-`; the label finds it whatever the name is:

    docker ps -a --filter status=created --filter label=io.culiops.agent-box.ca-scratch=default
    docker ps -a --filter status=exited --filter label=io.culiops.agent-box.gitstatus
    docker ps -a --filter status=exited --filter label=io.culiops.agent-box.clonefetch=default
    docker ps -a --filter status=exited --filter label=io.culiops.agent-box.clonerefresh=default
    docker ps -a --filter status=exited --filter label=io.culiops.agent-box.clonelist=default
    docker network ls --filter label=io.culiops.agent-box.instance=default
    docker network rm agentbox-egress-default

**A start over stops here and keeps the images**, which the next `culibox box setup` reuses. To remove CuliBox, remove the images too, and only when no other CuliBox on this Docker uses them:

    docker image ls --filter label=io.culiops.agent-box.dockerfile --format '{{.ID}}  {{.Repository}}:{{.Tag}}  {{.Size}}'

Remove one line at a time, naming it as `repository:tag`, and only a line whose repository is `culiops/culibox` or `culiops/agent-box`, or either with a `ghcr.io/` prefix. An image you built from the box image carries the same label: leave a line whose repository is not one of those four. Do not add `-f`: Docker then refuses an image a container still uses, which is the check you want. For a line whose tag is `<none>`, use its ID. Docker's build cache is shared with your other projects and is not touched.

    docker image rm REPOSITORY:TAG

**5. Lock the store key.** `culibox store lock` clears the unlocked copy in the kernel keyring. Leaving it would be harmless (a fresh `store init` at the same path replaces it, and it expires), but locking is one line. Run it the way you start the instance (the rules above):

    culibox store lock

**6. Delete the data folder, the data root, the link and the config.** `R` or `ROOT` can be a link: a legacy `~/.local/share/agent-box` that leads to another folder, or a `CULIBOX_HOME`, `AGENT_BOX_HOME` or `data_dir` that is a link. CuliBox uses such a link as spelled, and `rm -rf` on a link removes only the link, leaving the store, the account tokens, `backups/` and `audit.db` behind. So first find the real folders, in two new variables (`R` and `ROOT` stay as they are):

    RP="$(cd -P -- "${R:?}" >/dev/null && pwd -P)"
    ROOTP="$(cd -P -- "${ROOT:?}" >/dev/null && pwd -P)"
    printf 'R     %s\nRP    %s\nROOT  %s\nROOTP %s\n' "${R:?}" "${RP:?}" "${ROOT:?}" "${ROOTP:?}"

`RP` and `ROOTP` are the folders the commands below delete. When `R` is a link, `RP` is the folder it leads to; otherwise it is `R` under its real name. Check that both are this instance's data, never your home folder or a folder you keep. Then delete each real folder, and after it the link, if there is one. With no `data_dir`, `R` and `ROOT` are the same folder and the last two commands do nothing:

    rm -rf -- "${RP:?}"
    [ -L "${R:?}" ] && rm -- "${R:?}"
    rm -rf -- "${ROOTP:?}"
    [ -L "${ROOT:?}" ] && rm -- "${ROOT:?}"

If `rm` stops with permission errors (a box's Go module cache is read-only), run `chmod -R u+w -- "${RP:?}"` (and the same for `"${ROOTP:?}"`) and the `rm` again.

Only for the **default instance**, the links a move or an older setup left and the `~/.config` config. A link goes with `rm` alone, no `-r` and no trailing slash. The second line removes `~/.local/share/culibox` only when it is a link that now leads nowhere (it led to the folder you just deleted); left behind, it would make `culibox init` fail. Use an absolute `XDG_CONFIG_HOME` as CuliBox does, and `$HOME/.config` otherwise:

    [ -L "$HOME/.local/share/agent-box" ] && rm -- "$HOME/.local/share/agent-box"
    [ -L "$HOME/.local/share/culibox" ] && [ ! -e "$HOME/.local/share/culibox" ] && rm -- "$HOME/.local/share/culibox"
    case "$XDG_CONFIG_HOME" in /*) XDG="$XDG_CONFIG_HOME" ;; *) XDG="$HOME/.config" ;; esac
    rm -f -- "${XDG:?}/culibox/config.json" "${XDG:?}/agent-box/config.json"
    rmdir "${XDG:?}/culibox" "${XDG:?}/agent-box" 2>/dev/null

`rmdir` removes a folder only when it is empty; other files there are yours. For an instance started with `-config FILE`, delete that file yourself (`rm -f -- FILE`). Then, only after step 1 is done, and only for a folder that is the copy of a clone profile, each clone-mode copy folder you identified in step 1 (`rm -rf -- FOLDER`). For a start over the config must go too: while a `config.json` is found in the data root, the `~/.config` folders or at `-config`, `setup.sh` treats the install as already set up and does not run `culibox init`, and `culibox init` starts from that file instead of a fresh one.

**7. Remove the binaries** (removing CuliBox only; with more than one instance, only with the last):

    rm -f ~/.local/bin/culibox ~/.local/bin/culibox.prev

Remove `abduco` and `abduco.prev` from the same folder only if `setup.sh` or a tarball put them there:

    rm -f ~/.local/bin/abduco ~/.local/bin/abduco.prev

Use the folder you passed to `--prefix` if you did. Docker, Claude Code and abduco from your package manager are not CuliBox's; leave them or remove them with your package manager.

To start over, run `culibox init` now (with the same `CULIBOX_HOME` or `-config` as before): it asks the first-install questions again, and a store made at the same path gets a new passphrase.

## Notes on older releases

- `setup.sh` is attached to every release from `v0.36.0`, and it refuses a release older than `v0.35.0`, the first one that includes `culibox init`. To use an older release, follow [From source (manual)](#from-source-manual).
- Release tarballs from `v0.36.0` hold `abduco` next to `culibox`. Tarballs before that hold none, and `setup.sh` then leaves abduco to you.

## Upgrading

Upgrading an existing install, and going back: [UPGRADING.md](UPGRADING.md). A release install upgrades later from the banner on the CuliBox page, or with `culibox upgrade` in a terminal.
