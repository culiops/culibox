# Running CuliBox on macOS

Sessions run as your user (host tier, **not contained**) unless you set up the
boxed tier, which runs them in a container inside CuliBox's own colima VM; see
[Boxed tier](#boxed-tier-contained-sessions) below.

## Install

Download the installer from the newest release, read it, run it:

    curl -fsSLO https://github.com/culiops/culibox/releases/latest/download/setup.sh
    sh setup.sh

It installs a checksum-verified `culibox` into `~/.local/bin`, with the `abduco`
the release ships next to it (from `v0.36.0`; CuliBox uses that one first, so no
`brew install abduco` is needed), and then runs `culibox init`, which sets up
everything else. It is a POSIX `sh` script
that never uses `sudo` and installs only under the install folder; it downloads
and builds in a temporary folder that it removes, and with `--from-source` it may
run `brew install go` after an explicit `y`. Read it before you run it. Options: `--version vX.Y.Z` (default: the newest published
release), `--from-source` (build that release instead of downloading a binary,
see below) and `--prefix DIR` (default `~/.local/bin`, or `$PREFIX`).

**`setup.sh` refuses a release older than `v0.35.0`.** The script knows the first
version that ships `init` (`MIN_VERSION`, currently `v0.35.0`) and stops with a
clear message when the release is older, or when there is none.

With `gh` logged in, the script also uses it for the release lookup and downloads.

### What `setup.sh` does

Each step prints `==> <what>` before it runs. To do it by hand, follow the same steps:

1. **Checks the platform.** macOS or Linux, on amd64 (`x86_64`) or arm64. Anything else is refused.
2. **Picks the version.** `--version` as given (it must look like `vX.Y.Z`), else the newest published release (`gh release view`, or the GitHub releases API). A version older than `MIN_VERSION` is refused. The tag is resolved once and every later URL uses it.
3. **Stops early when that version is already installed.** It runs `~/.local/bin/culibox version` and, on a match, skips the download and goes straight to step 6.
4. **Gets the binary.** Into a temporary folder it downloads `culibox_<version>_<os>_<arch>.tar.gz` and `SHA256SUMS` from the release (with `gh release download` when `gh` is logged in, else `curl`). It finds the tarball's one line in `SHA256SUMS` and compares it with `shasum -a 256` (or `sha256sum`); a missing line, a repeated line or a mismatch installs nothing. It then checks the build attestation with `gh attestation verify <tarball> --repo culiops/culibox`; a rejected attestation, or a repository whose visibility it cannot read, installs nothing. With `gh` missing, logged out or without `gh attestation`, it prints "provenance not checked" and relies on the checksum. Last, it extracts `culibox` from the tarball, and `abduco` too when the tarball holds one (a member that is not a regular file installs nothing). A tarball without `abduco` installs as before, and init checks for one. Nothing downloaded runs before its checksum matched.
   With `--from-source` it instead clones the tag (`git clone --depth 1 --branch <tag>`), needs a Go at least as new as the `go` line of that `go.mod`, and builds `CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=<tag> -X main.commit=<sha>" -o <temp>/culibox ./cmd/culibox` in the temporary folder, never in a source tree you keep. If Go is missing or too old it asks `Install go via brew? [y/N]`; it never installs Homebrew (it prints the official install line from <https://brew.sh> and stops). It downloads no abduco binary: when no `abduco` is in the install folder or on `PATH` and `cc` and `make` are present, it builds the pinned abduco with the clone's `scripts/ci/install-abduco.sh` (which checks the source's sha256 before unpacking); otherwise, or if that build fails, it prints how to install abduco and carries on.
5. **Installs.** Into `~/.local/bin/culibox` (creating the folder). If a different `culibox` was there, it first copies it to `culibox.prev` and prints `rollback: mv -f <path>.prev <path>`. It writes a side file and renames it, so a half-written binary is never in place. It prints the `export PATH=...` line to add to your shell's rc file when the folder is not on `PATH`. An `abduco` it got goes to `~/.local/bin/abduco` the same way; a different `abduco` already there is kept as `abduco.prev`, and an identical one is left alone.
6. **Runs `culibox init`, or restarts and checks.** A fresh install runs init (so does `--init`, and so does a `culibox` that cannot answer `culibox init -check`). On a Mac where CuliBox is already set up, it does not ask the init questions again: it restarts the LaunchAgent when `culibox service` installed one, or prints the restart line, then prints the `culibox box setup` line (it can start or change the box VM, so it is not run for you) and runs `culibox doctor`. When the version did not change, nothing is restarted and no `box setup` line is printed. `box setup -recreate` is never run for you: doctor says when it is needed.

### What `culibox init` does

`culibox init` is a guided first-time setup. It needs a terminal (it asks questions): without one it lists what it would check and exits 2. Every step prints `== step N/8: <what>` and then exactly one of `done`, `already done: <why>`, `skipped: <why>` or `stopped: <what to do next>`. A stopped step exits 1 and gives the command to finish by hand; run `culibox init` again afterwards, and it continues from where the machine is. A run through all eight steps exits 0 when `culibox doctor` found no FAIL. Run it as `culibox init [-config <path>]`; `-config` must name a file that exists (leave it out and init creates `<data root>/config.json`). The questions and the reasons for them are in a table in [INSTALL.md](INSTALL.md#what-culibox-init-asks); this section adds what is specific to a Mac.

1. **Dependencies.** Needs macOS 13 or newer, and `abduco`, `docker`, `colima` (macOS only) and `claude` on `PATH` (a binary you set in config, such as `docker_bin`, is looked up instead). An `abduco` next to the `culibox` binary counts too, because CuliBox uses that one first (see `abduco_bin` in [CONFIG.md](CONFIG.md)). For each missing one it asks, per package, ``Install <name> with `brew install ...`? [y/N]`` and runs only what you answered `y` to: `brew install abduco`, `brew install docker`, `brew install colima`, `brew install --cask claude-code`. By hand: run those. It never uses `sudo` and never installs Homebrew. On Linux it only prints the install commands.
2. **Data root.** `~/.local/share/culibox` (or `$CULIBOX_HOME`), created with mode 0700 when absent. By hand: `mkdir -p -m 700 ~/.local/share/culibox`.
3. **Workspace folder.** Asks for the folder where your agents work (default: `default_cwd` from your config). A box mounts the whole folder, so it must be a project folder: not the filesystem root, your home or a folder that contains it, and not CuliBox's own folders (the data root, the folder of the config file). It offers to create a folder that does not exist. Give one project folder. A git repo gets a private copy (your files and checked-out branch are not touched, and the agent's work comes back as `box/<branch>` branches); any other folder is shared read/write. If the folder holds git repos but is not one itself, init warns that those repos can never get a private copy once a box runs on it, and asks `Use this folder anyway? [y/N]` (default No, which asks for the folder again). On a fresh install, an empty answer starts at Desk (`~/culibox`) instead; see [Desk](#desk) below and the [init table](INSTALL.md#what-culibox-init-asks).
4. **VM size (macOS only).** Proposes the box VM's size and asks you to press Enter or type `<CPUs> <GiB>`: CPUs = half the Mac's cores (at least 2), RAM = a quarter of the Mac's RAM in whole GiB, between 4 and 8. This is inferred from the Mac's size, not measured. When `box_vm_cpus` and `box_vm_memory_gib` are both set in your config, it proposes those instead. When the VM already exists it prints `already done` and asks nothing (a size change on an existing VM needs `culibox box setup -recreate`, which init never runs). On Linux the step is skipped.
5. **Config.** Sets `default_runtime` to `box`, `default_cwd` to the workspace, `box_vm_cpus` and `box_vm_memory_gib` to the VM size, and adds a `claude` agent when there is none; it sets no `account` (step 6 does, only on an install that still has a `claude-box` account). It shows the file it would write (or a diff against yours; it rewrites your file with sorted keys and two-space indent) and asks before it writes, atomically and mode 0600, never through a symlink. It writes the config file in use: `-config <path>` if given (the file must already exist), else the one CuliBox finds, else `<data root>/config.json`, which init creates. By hand: put the same keys in that file (see [Configuration](CONFIG.md)). The config is written before the token step, so stopping later keeps your workspace answer.
6. **Claude token.** It first asks `Set up a Claude token for boxes now? [Y/n]`; no means no store and no token, and init goes on. Otherwise it creates the [encrypted store](STORE.md) if there is none (the key goes in your login Keychain, so there is no passphrase), offers to run `claude setup-token` (it opens a browser), and asks you to paste the token with the input hidden. Sign in with the Claude account you use in your terminal. The token goes into the store as `ACCT_DEFAULT_TOKEN` and the `default` account uses it; no account is created and no `account` is written to your config. Init names each `claude` agent in the config that uses another account, because it does not sign in with this token. By hand: `culibox store init`, `claude setup-token`, then in Settings → Agent accounts press **Set up a token for boxes** on the `default` row. A token that is already there is kept unless you answer yes to `Replace the token?`. An install that still has the `claude-box` account an earlier init made, not [combined](UPGRADING.md#one-account-default-holds-the-box-token) with `default`, keeps the token there (`ACCT_CLAUDE_BOX_TOKEN`). Once it is stored, init writes `account` as `claude-box` on every `claude` agent that has none, in a second small write of the config: no question when this run stored the token, and `Link the claude profile to account claude-box?` (default No) when it kept a token from an earlier run. A `claude` agent that already uses another account is left alone. The token is never printed and never written to `config.json`.
7. **Box setup.** On macOS the order depends on the VM. **No VM yet:** init first adds the workspace to the box VM's folders (`culibox box share add <workspace>`; nothing is added when a listed folder already covers it), then runs `culibox box setup` (creates the VM, gets the image, checks containment). Setup starts the VM with that list, so the first start already has the workspace. **A VM that is set up but stopped** (after a reboot or `culibox box stop`): `box setup` refuses to apply a changed folder list to a VM that is not running, so init adds the folder and, when the VM does not have it, asks `Apply it now? [Y/n]` and runs `culibox box share apply -force`. That is safe because init only does it when the VM is provably down (colima says so and nothing answers on its docker socket), and it checks that again after you answer, since the prompt can wait while `culibox serve` starts the VM for a boxed spawn; if the VM has started by then, init runs the plain `culibox box share apply` instead, which refuses while a box runs. The apply starts the VM with the list, and then `box setup` runs. If you answer no, init stops and tells you to run `culibox init` again, which checks the VM first (`-force` is only safe while the VM is still stopped). **A running VM:** init runs `box setup` first (unless the box is already ready and you answer no to `Run box setup again?`). When only the folder list differs, setup itself restarts the VM (a stop and start, printed), and it refuses while a box runs. Then init adds the workspace and, when the VM does not have it yet, asks `Apply it now? [Y/n]` and runs `culibox box share apply` with its step lines shown; the restart ends the sessions in the VM, and the apply refuses while a box runs (stop them, or run `culibox box share apply -force` yourself). Either way init ends the step with `done` only when a read & write folder the VM mounts holds the workspace (a whole-home VM mounts your home folder, so it holds a workspace under home, not one on another volume); another unapplied change in the list does not hold it up. **Desk:** on a fresh install init has made Desk by now, and adds it to the VM's folders read & write in this same step, with the workspace, so it costs no restart of its own (a folder the list already covers is left alone, and when the workspace is Desk itself it is the same folder). **The folder for private copies:** in the same step init also adds `~/box-clones`, where the copy dialog puts private copies of git repos by default, to the VM's folders read & write, and creates it (mode 0700) when it is missing. It does so only where the VM starts or restarts with the list anyway (before the first `box setup`, or in the apply that gives the VM the workspace), so it never adds a restart. On a VM that already has the workspace, init does not restart the VM or change the list for it; when the VM lacks `~/box-clones`, init prints the two commands that add it: `culibox box share add ~/box-clones`, then `culibox box share apply` (restarts the VM). Init never adds `~/box-clones` when that would make a folder the list shares read-only writable; it says why and goes on. If `box setup` fails on an existing VM, init stops and says to stop the boxes or run `culibox box setup -force` (ends the running boxes and their sessions).
8. **Doctor and login URL.** Runs `culibox doctor`. When init will exit 0, it then asks `Run CuliBox as a service, so it starts when you log in and keeps running? [y/N]` (not asked when the LaunchAgent is already installed); yes runs `culibox service install`. A LaunchAgent belongs to the Mac's GUI login session: over ssh the install refuses, init prints why and goes on. With the service installed, init prints `CuliBox runs as a service now` instead of the start line; otherwise it prints how to start CuliBox (`culibox serve`, or its full path when its folder is not on your `PATH`). Then it prints the login URL with the login token. While the bind is loopback it also prints the line for opening the page from another machine: `ssh -L <port>:127.0.0.1:<port> <this host>`. A FAIL in doctor makes the run stop with exit 1, except an AWS connection or binding row: init lists those under `needs attention` and exits 0, since CuliBox itself is ready.

### From source (manual)

    brew install go abduco
    git clone https://github.com/culiops/culibox.git && cd culibox
    mkdir -p ~/.local/bin
    go build -ldflags "-X main.commit=$(git rev-parse --short HEAD) -X main.version=$(scripts/version.sh)" -o ~/.local/bin/culibox ./cmd/culibox
    go test ./internal/procinfo/... ./internal/abduco/... ./internal/session/... ./internal/config/...
    culibox init

Build into `~/.local/bin`, not into the source folder: a folder that holds a program CuliBox runs can only be shared with the box VM read-only. Add `~/.local/bin` to your `PATH` if it is not there.

A binary that `setup.sh` installs or that you build yourself is not quarantined by Gatekeeper.

## Check the machine

    culibox doctor

Every line is PASS, WARN or FAIL. The report contains no secrets, so it is safe
to paste into an issue.

## Run

    culibox serve

With no config file, CuliBox listens on `127.0.0.1:8899` and prints a login
URL containing a login token (`#token=…`), generated on first start and kept in
`~/.local/share/culibox/login.token`. Open the URL in a browser on the same Mac.
To open it from another machine, forward the port: `ssh -L 8899:127.0.0.1:8899 <this Mac>` (see [Remote access](REMOTE-ACCESS.md)).

Closing the terminal tab stops CuliBox but not your sessions; run
`culibox serve` again and they reattach. Only one CuliBox can serve a data
directory at a time.

To run it without a terminal tab, and have it start when you log in (`culibox init` offers this in its last step; or run it yourself):

    culibox service install

This writes a LaunchAgent, `~/Library/LaunchAgents/dev.culiops.culibox.plist`,
and loads it (`launchctl bootstrap gui/<uid>`). Run it from a terminal in your
Mac login, not over ssh: a LaunchAgent belongs to your GUI login session, and it
runs while you are logged in. The box VM still starts only with the first boxed
session. The service gets the `PATH` of the shell you ran `install` from, so
Homebrew's `/opt/homebrew/bin` (docker, colima, git, claude) is found; run
`install` again after you change `PATH` or replace the `culibox` binary (move the
new file into place, never `cp` it over the running one; see
[Upgrading](UPGRADING.md#how-to-upgrade)).
`culibox service status` shows whether it runs, `culibox service uninstall`
unloads it and removes the plist (only one CuliBox wrote), and sessions survive
both. Logs go to `service.log` in the data root. The rules and refusals are in
[INSTALL.md](INSTALL.md#run-as-a-service). To remove CuliBox entirely or start over, see
[Start over or remove CuliBox (macOS)](#start-over-or-remove-culibox-macos).

## Browser notes

Safari does not repaint a tab icon while a page is open. CuliBox swaps its icon to show an
amber dot when a session needs you and a grey hollow dot when it cannot reach the server.
In Safari the tab keeps the CuliBox logo in every state
(measured on Safari 27.2). The state is still in the tab title: `(N)` when N things need
you, `✓N` for N finished sessions, and an `Offline ·` prefix when the server cannot be
reached. Settings > Alerts says the same.

In a page an agent made ([Pages from the agent](FEATURES.md)), Safari does not tell CuliBox
about a click inside the page, and on an iPhone or iPad no browser does. Pick an option with the
buttons under the page; an option pressed in the page, and a link in it, do nothing there. A
keyboard shortcut pressed while the page has the keyboard stays with the browser, and on a phone
the page can start at its top again when you come back to it. This is what WebKit does with a page that
may run no script (measured on Playwright's WebKit 26.4 on Linux, at desktop and iPhone size; not
yet tried in Safari itself).

## Configure

Everything CuliBox writes lives in one directory, `~/.local/share/culibox`
(set `CULIBOX_HOME` to an absolute path to move it): its config, login token,
session records, profiles and analytics. Back it up, move it or delete it as a
unit. Claude Code's own files stay in `~/.claude`; CuliBox only reads them. The one
exception is the abduco socket directory, `/tmp/agent-box-<uid>-<hash>`, because macOS
caps a socket path at 103 bytes; it holds only live sockets. Its name keeps the `agent-box` prefix.

A Mac that has a box VM cannot move its data folder, because Lima and colima keep
absolute paths into it; see [From agent-box](UPGRADING.md#from-agent-box). The colima
profile is named `agent-box` and the Keychain item `agent-box-store` on every
install; nothing needs to be redone.

Optional config: `~/.local/share/culibox/config.json` (see `config.example.json`), or
pass `-config <path>`. When `CULIBOX_HOME` is unset, `~/.config/culibox/config.json`
(or `$XDG_CONFIG_HOME/culibox/config.json`) is read as a fallback, and so is
`~/.config/agent-box/config.json` (see [Configuration](CONFIG.md)). A
`config.json` in the current directory is deliberately not read, so running CuliBox
inside a cloned repo never loads that repo's config. To reach
CuliBox through a reverse proxy, add its hostname to `allowed_hosts`; any other
Host header is refused.

## Rotate credentials

These files sit in the data directory (default `~/.local/share/culibox`).

- New login token: delete `login.token` and restart.
- Log out every browser: delete `cookie.secret` and restart.
- New relay secret (what the box VM's relay and CuliBox's proxy and broker
  prove to each other): delete `relay2.secret` and restart. The relay is
  replaced when CuliBox starts with the box VM running, or at the next boxed
  spawn, so connections open through it drop once.

## Telegram

[Telegram](TELEGRAM.md) needs nothing extra on a Mac. It has not been tried on a Mac yet.
Two things differ from Linux:

- **There is no lock to stop it with.** The bot's token is in the encrypted store, whose key is in
  the login Keychain, and `culibox store lock` does nothing on a Mac. To stop Telegram at
  once, press **Pause** in Settings > Telegram, or send `/pause` from your phone.
- **A Mac that sleeps sends nothing.** Its agents sleep too. After it wakes, CuliBox goes on.

## Boxed tier (contained sessions)

A boxed session runs in a container inside CuliBox's **own** colima VM, which
lives under the data root (`<data root>/vm`). It never becomes your docker
context and never edits `~/.ssh/config`.

`culibox init` runs these for you (steps 1 and 7); by hand:

    brew install colima docker
    culibox box setup
    culibox doctor

`box setup` runs once: it creates the VM, pulls the release's published image into it (or builds natively when the pull fails, with a source build, or when `box_image` is `culiops/culibox:base`) and checks containment. Before it pulls, it checks the image's build provenance on the Mac itself, and a failed check stops `box setup`: it does not build instead ([Build provenance](BOX-IMAGE.md#build-provenance)). `doctor` then shows the "boxed tier", "box image" and "containment" lines.

- `box setup` also cleans up the VM's Docker: it removes old box images a registry can supply again and the image it replaced (an instance pinned to that image's dated tag from a config `box setup` cannot see needs `box setup -rebuild` and its `box_image` updated to the new dated tag), and lists the other unused local builds with their sizes. `box setup -prune-local` removes ALL the listed ones, `-no-prune` keeps everything. The `docker image rm` lines it prints carry the VM's `--host` and `--config`, quoted for the shell, because the plain `docker` CLI on the Mac is not the VM's. Each data folder has its own VM (in `<data folder>/vm`). Every config that uses that data folder runs its boxes in that VM, including a `-config` file without `data_dir`. `box setup` reads only the configs in the places [INSTALL](INSTALL.md#from-source-manual) names, so it never removes a local build on its own.
- The VM starts on the first boxed spawn (expect 20–30 s) and keeps running. If it does not start or does not answer in time, the refused start keeps its reason on New session and offers **Try again**, which starts it once more. CuliBox's log has the cause, and `culibox box status` and `culibox doctor` show the VM.
  `culibox box stop` frees its memory (default all your Mac's cores and half
  its RAM in whole GiB, at least 4 GiB; `box_vm_cpus`, `box_vm_memory_gib` in
  config.json; `culibox init` instead proposes a smaller size, half the cores
  and a quarter of the RAM, and writes it to config.json). It refuses while any box is running, even
  an idle one; `culibox box stop -force` stops the VM anyway and ends those
  sessions. `culibox box status` shows the VM, the image and the boxes. After a Mac restart the VM is stopped and the sessions come back as stopped rows; the first boxed reopen starts the VM, so **Reopen all** takes 20–30 s longer.
- **VM size.** An existing VM keeps the size it was created with: while
  `box_vm_cpus` and `box_vm_memory_gib` are unset, CuliBox reads them back
  from the VM and nothing reads as changed. The host-derived default (every
  core, half the RAM) applies only when the VM is first set up, or after
  `culibox box setup -recreate`, which deletes the VM, so its images and
  cache go too (box homes live on the host and stay) and the next setup
  pulls or rebuilds the image. Setting either key explicitly to a different size also
  changes the VM, and `culibox doctor` then reports the change until you run
  `box setup -recreate`. Boxes size their memory from the VM (by default half
  of it, but at least `4g` or all of the VM if it has less), so the VM size is
  what bounds every box on a Mac.
- Workspaces must be inside a folder the VM shares read & write (see
  [VM folders](#vm-folders); a read-only folder is refused with its own error),
  and must not be, contain or sit inside the data root (it holds the VM's own
  settings and SSH key). They also must not be or contain the directory of the
  config file CuliBox reads, or of `profiles_path` (symlinks are followed to
  their targets); a folder below those is fine.
- A box cannot reach services listening on your Mac's 127.0.0.1, other than
  CuliBox's own credential broker and the egress proxy (see below). CuliBox
  checks this on every new box and refuses the box if the check fails.
- Claude Code keeps its macOS login in the Keychain, which a box cannot read.
  `culibox init` offers to create a long-lived token with `claude setup-token` and keeps it
  in the encrypted store for the `default` account
  (see [What `culibox init` does](#what-culibox-init-does), step 6). To do it by hand, or to
  change the token later, paste a `claude setup-token` token on the `default`
  row in Settings → Agent accounts; it needs no `secret_sources` entry.
  A Host session takes this token only when your own login has ended, or when
  Claude refused it and you chose **Use the saved token** on the session's card.
  Neither check is verified on macOS yet.
- Requirements: macOS 13+, Apple Silicon (Intel Macs untested), colima 0.10.2+.
  colima 0.8.1 through 0.10.1 add their own cache folder to the VM, which the
  box VM folder check refuses, so every boxed spawn would be refused. `init`
  offers `brew upgrade colima`; `doctor` and `box setup` refuse an older one.
- After `brew upgrade colima`, the box VM the older colima set up keeps its
  disk size. colima 0.10.3 with lima 2.3.0 refused to start a VM made by
  colima 0.8.1: it asked lima to shrink the VM's 100 GiB disk ("disk shrinking
  is not supported"; measured on a Mac, 2026-11-25 and 2026-11-30). CuliBox now
  reads the disk's size from the VM before each start and passes it to colima,
  so the next start (a boxed spawn or `culibox box setup`) brings the VM up at
  its old size. Then run `culibox doctor`: if it says the box VM still has the
  cache folder an older colima added, run `culibox box setup -recreate`. If a
  start still fails with the disk error, CuliBox names it and the way out,
  `culibox box setup -recreate -force` (the VM cannot start, so no box can run
  in it).
- Not yet tested: company VPN/split-DNS from inside a box.
- File-heavy work (`npm install`, large builds) is slower boxed than on the host
  tier: the workspace crosses a VM file share (virtiofs).
- If doctor warns about the VM's mount type, `culibox box setup -recreate`
  deletes and recreates the VM. Like `box stop`, it refuses while any box is
  running, and also when the VM is not running (its boxes cannot be checked
  then); add `-force` to go ahead and end any sessions in it.
- Clone mode (a box works on a private copy of a repo and its branches come
  home for review) runs here too, in the box VM. The repo must be inside a VM
  folder and its copy inside a read-write one; anything else is refused. `culibox clone fetch`
  needs the VM running and never starts it. See
  [Clone mode](CLONE-MODE.md#on-macos). Tested end to end on a Mac (macOS 27.2.1,
  colima 0.10.3): work comes back as a `box/<branch>` and a refresh fast-forwards the clone.
  The returns after each agent turn and before a Host session are not yet tested on a Mac.
- Restart `culibox serve` after any `box setup -recreate`. A running
  CuliBox keeps the VM settings it read when it started, so until the
  restart it sizes new boxes from the old VM, and a failed boxed spawn can
  still tell you to recreate. `culibox doctor` reads the VM fresh each run.

### VM folders

Once the folder list is applied, the box VM does not share your home folder.
It sees only the folders on its list, each read-write or read-only,
plus six parts of CuliBox's own data folder: `boxstate` (read-write), and
`bundle`, `broker`, `ca`, `library-sessions` and `tools/store` (read-only;
`library-sessions` holds the Library skills and MCP settings each session's box
reads, `tools/store` the installed tools). Nothing else in the data folder is
visible to the VM, so the config file, credentials and the VM's own
`colima.yaml` are out of reach.

The Library store itself, with its pinned skills and plugins, stays on the Mac.
Only the per-session copies, plugins included, reach the VM through
`library-sessions`, the way the skill copies do. The skill copies of Host
sessions are in `library-host-sessions`, which stays on the Mac too: the VM
does not share it. A plugin's scripts are
expected to keep their run permission through the VM share; this has not been
run on a Mac yet. A plugin whose paths differ only in letter case
is refused when you add it, because a Mac folder usually does not tell such
paths apart.

A box VM set up by an older CuliBox lacks `library-sessions`, `tools/store` or both. If that VM is stopped when CuliBox next starts it, and your own folder list has no pending change and the VM has no other drift, CuliBox adds what is missing to the VM's list at that start and writes a line to its log; otherwise Settings › VM folders offers the Apply.

The list is kept in `vm-shares.json` in the data folder, written only by
CuliBox (it is not a `config.json` key; see [Configuration](CONFIG.md#vm-folders)).
On the first run CuliBox builds it from what your profiles already use: their
workspaces, clone sources (read-only) and clone parents, context paths
(read-only), plus the folders
boxed sessions have already run in.

- Memory needs no folder here. A box sees the host's Claude memory through a copy
  CuliBox keeps under `boxstate`, which the VM already shares, and box notes and
  docs are copied by CuliBox on the Mac itself. A `~/.claude/projects/<slug>/memory`
  folder that an earlier CuliBox put on the list stays shared read-only and
  does nothing now; you can remove it in Settings › VM folders.
- Manage it in Settings › VM folders, or with `culibox box share list`,
  `add <dir> [-ro]`, `rm <dir>` and `apply [-force]`. A change is saved at
  once but reaches the VM only when you apply it.
  A folder change or Apply is refused when its audit row cannot be written, and then
  nothing changes.
- Wherever CuliBox says a folder is not shared with the box VM, it says it in the same words
  ("`<folder>` is not shared with the box VM") and offers **Share this folder…**, which opens
  Settings › VM folders (with the folder filled in, read & write, except for a folder already
  listed but not applied, where the list opens with no card). That is the line under Workspace
  in New session and the warning under it, the private-copy dialog's location line (New session
  keeps your form first, as above), the project page's Folder and More settings copy location, and
  the toast of a refused Restart. Adding the folder and applying stay your clicks.
- When a start is refused because the VM's folders do not match the folder list, the refusal offers **Open VM folders**, which opens Settings › VM folders where **Apply** is. `culibox doctor` shows the same mismatch ("box VM folders").
- The VM seeing a folder and a box seeing it are two steps. A VM folder is not in a box until a
  project uses it as its workspace, a copy location, a readable path or a clone original. Each row in
  Settings › VM folders names its uses ("Workspace of X", "Copies of X kept here", "Readable path of X",
  "Original of X") or says "In no box yet", with **Use in a project…**: pick a boxed project and its
  readable paths open with the folder filled in, unsaved. The Add card says the same. In a project's
  readable paths, a path the VM cannot see shows the not-shared sentence and **Share this folder…**.
- Applying stops the VM, rewrites its folder settings and starts it again. It
  takes about 20 seconds, ends running boxes (so it refuses while any run,
  unless you use `-force`; it also refuses when the VM reads as not running,
  because running boxes cannot be ruled out, and needs `-force` then too) and keeps the images and the cache. It never
  deletes the VM. `culibox box setup` applies a folder-list-only change the
  same way.
- CuliBox refuses a folder that is your home folder or contains it, that
  overlaps its data folder, that holds CuliBox's own config, profiles or
  bundle source directory (a share may not be, contain or, for the data folder
  and the bundle source, sit inside one; symlinks are followed), or that holds
  keys or sockets: `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.colima`, `~/.lima`, `~/Library`,
  `~/.config/gcloud`, `~/.config/gh`, `~/.azure`, `~/.terraform.d`,
  `~/.password-store`, `~/.config/op`, and `~/.claude` apart from a project's
  `memory` folder. That folder, and anything inside it, can only be shared
  read-only: your own Claude Code loads what is in it. A folder that is or
  holds the folder of a program CuliBox runs (docker, colima, limactl or
  CuliBox itself, symlinks followed) cannot be shared read & write, because a
  box that could write there could replace the program; read-only is fine.
  If the programs live in `/opt/homebrew` or `/usr/local`, those folders are
  read-only at most, and so is a project folder you built `culibox` in.
  Folders on the list
  never contain one another: adding a parent absorbs the entries inside it, and a read-write folder cannot sit
  inside a read-only one.
- A boxed spawn checks the folders against what the running VM actually
  has, not against your saved list. A folder you added but have not applied is
  refused, with an offer to share it.
- A VM whose folder list was never applied still shares your whole home
  folder. Nothing breaks: `culibox doctor` ("box VM folders") and Settings
  warn about it, and the home share goes away when you apply the list.
- Switching a folder between read-write and read-only takes effect on one apply: after the
  start CuliBox remounts any folder the VM still shows at its old mode, then checks the
  folder list again. A missing or extra folder is never remounted, and a remount that
  fails or does not hold fails the apply.
- What a VM escape can reach: only the folders on the list (read-write or
  read-only as listed) and CuliBox's six data parts (`boxstate`
  read-write; `bundle`, `broker`, `ca`, `library-sessions` and `tools/store`
  read-only). Everything inside a
  listed folder is reachable, so keep secrets out of shared folders. CuliBox
  refuses to share its own config, profiles and data directories and the
  known credential folders above.

### Desk

Desk (see [Features](FEATURES.md#run-and-steer)) is a folder in your home, `~/culibox`, that CuliBox makes for notes and the user guides. The box VM can run a session there only when the folder is shared with it read & write, like any workspace.

- **A fresh `culibox init`** shares it in the same step as the project folder and `~/box-clones`, so there is no extra VM restart.
- **After an upgrade** Desk does not exist until you press the Desk button. The first click opens a notice that names the folder and says this restarts the box VM. **Create and start** makes the folder, adds it to the VM's folders read & write, applies the list (a stop and start, about 20 seconds, as in [VM folders](#vm-folders)) and starts the session when the VM is back. When a folder on the list already covers `~/culibox`, nothing is added and nothing restarts. Nothing is moved: the only things written are the new folder, `desk.json`, an entry in `workspace-roots.json` (Desk becomes a workspace root), the VM folder entry when one is needed (`vm-shares.json`) and an audit row.
- **A restart ends the sessions in the VM, so the click is refused while any box runs** (an idle box counts: its session ends too). Nothing is made, and the notice lists the boxes to end first. If CuliBox cannot tell whether any run, because Docker does not answer or the VM does not read as running while colima does not say it is stopped, it counts that as busy, makes nothing and says to try again in a moment. Press the button again once the boxes are gone.
- **If the restart fails,** Desk stays made, and the next click tries the share again.
- **Guides in a box.** `guides/` and the Desk marker are mounted read-only inside the shared read-write folder, as the in-place guard's files are. A read-only bind of a single file holds for one spelling of its name only, so on a case-insensitive volume CuliBox also sets the immutable flag on the marker while a Desk box runs, as it does on the guard's files (see [In-place guard](#in-place-guard)); a folder's bind, such as `guides/`, holds under every spelling. When Desk sits inside a project folder you box, its marker there is bound read-only but not flagged, so an agent in that box can still change it through another letter case: Desk then asks for Repair.

### Kept box folders

Kept box folders (see [Features](FEATURES.md)) live under `boxstate/.kept/` and reach the box through the `boxstate` share. They need no extra setup and no VM folder entry. Because the VM can write `boxstate`, CuliBox reads every file there without following links and trusts a store's profile only when its state matches its folder name.

### Workspace roots outside the shared folders

Settings › Workspace roots lists the folders the web UI's Files, git and search can open (see [Configuration](CONFIG.md#workspace-roots)). On a Mac, `/Volumes/<disk>/proj` is a common one, and it is outside the folders the box VM shares. Git status runs in a container inside the VM, so a root the VM cannot see has no git, on the host tier too, and a box cannot start there. When you start a session in such a folder, the line under Workspace in New session says so, and so does the root's row in Settings › Workspace roots, each with a **Share this folder…** button. The button opens Settings › VM folders with the folder filled in; adding it there is your call, and it reaches the VM only when you apply (a VM restart, which ends running boxes). The folder can still become a root without being shared; only git and boxes need the share.

### Health and resources

Settings › Health (see [Features](FEATURES.md)) works the same on a Mac, with these differences.

- The data folder's size includes the box VM's disk image under `vm/`. The image is a sparse file, so CuliBox counts the blocks it uses on your Mac, not the size it could grow to. That is the number `du` prints. `ls -l` prints the larger one.
- The disk that holds the data folder, and so the box VM's image, is the one the low-disk banner watches.
- Docker storage is read through the box VM's own socket, so the images, build cache, containers and volumes it lists are all CuliBox's. It is the same as running `docker system df` with the `--host` and `--config` that CuliBox uses. Your own Docker (Docker Desktop, another colima) is not in the numbers.
- CuliBox never starts the VM to measure it. While the VM is stopped, the Docker part reads "unavailable: box VM stopped".
- The CuliBox row in Settings › Health (a card on a phone) reads the process table with one `/bin/ps` per sample. It asks for each process's pid, memory, CPU time and state, and the kernel's process table gives the rest. It never reads a process's arguments or environment. The server's open files are counted from `/dev/fd`. Samples are taken only while Settings › Health is open.
- A process that `ps` reports in uninterruptible wait (state `U`) shows as "waiting (D)", the same word as on Linux. On a Mac this can happen to host processes too.
- Memory is resident memory added up over the processes, as `ps -o rss` reports it, so a shared page counts once for each process. Activity Monitor's Memory column shows the memory footprint, which is a different measure and can differ. CPU is a share of the whole Mac: 100 % means every core is busy. Activity Monitor shows a percent of one core, so its CPU number can be higher.
- The "colima" kind counts colima, limactl and ssh processes that CuliBox itself started and that are still in its process tree, for example a `colima ssh` or a `colima status` it runs. The VM's own long-running processes (the lima host agent and the Virtualization process) run detached and are not counted here. The box VM gets its own line later.
- The Memory and CPU rows of Health (the Host card on a phone) are approximate on a Mac, and it says so. Memory is installed memory minus what macOS can hand back without swapping (free, purgeable and file-cache pages), read with `sysctl`. CPU adds up the per-process rates that one `ps` per sample gives. Load is `sysctl vm.loadavg`. Activity Monitor and `vm_stat` count memory differently, so expect the numbers to differ by a few percent. A read that fails says "unavailable on macOS" with the reason, never 0.
- Box numbers (memory, CPU, the memory cap, the Box VM line) are read inside the VM with one `colima ssh` per sample. A box's CPU percent is of its CPU cap when `box_cpus` sets one, else of the VM's cores, and the Box VM line shows memory used inside the VM against `box_vm_memory_gib`.
- CuliBox never starts the VM to read these. While the VM is stopped, or its state is not known, no `colima ssh` and no `docker inspect` or `docker top` about a box runs. A session's line, and its open process list, then read "usage unavailable", and its tooltip gives the reason: "box VM stopped" when the VM is known to be stopped, "box VM state unknown" when its state is not known. The Box VM line reads "unavailable on macOS: " and the same reason.
- The low-disk banner and Health's Disks row (a card on a phone) also watch the free space inside the box VM (its Docker disk). It is taken from the latest sample, and only when that sample is less than 5 minutes old. With no recent sample, Health does not show a VM disk, and the banner covers only the disk that holds the data folder.
- Samples are taken every 30 seconds while the session list is visible, and every 5 seconds while Settings › Health or a process list is open. `docker top` runs, through the VM, only for a box at its memory cap and for an open process list.
- Free space on APFS leaves out purgeable space, which macOS gives back when it needs it. CuliBox can therefore call a disk "low" earlier than Finder does.

### Every box

Every box, with or without a credential binding (AWS connections, a `github` binding or static tokens), gets a locked-down network.
A box on Linux has none at all ([A box's network](SECURITY.md#host-services)); here it sits on an
internal Docker network inside the VM (`172.29.72.0/24`, gateway `172.29.72.1`),
with no route to the internet, no DNS, and no route to other boxes. The only
way out is a small relay container, `agentbox-relay-<instance>`, that runs on
the VM's own network and listens on `172.29.72.1` only. It forwards exactly
two ports from there to your Mac: CuliBox's egress proxy (port `egress_port`,
default 9072) and the credential broker (port `broker_port`, default 9071),
both of which listen on `127.0.0.1` on the Mac. The broker port also carries the MCP streams of a Library server that needs a token (the pipe in the box talks to the broker like the other broker routes), so an unbound box reaches it the same way a bound one does; this is inferred from the firewall rules and has not been run on a Mac yet (Mac row MB1). A profile without a binding
reaches any public host on port 443 through the proxy ("open" in the steer
rail); a profile with bindings reaches only the hosts they allow. Rules in the
VM's firewall let the box subnet reach those two ports and nothing else, and
keep every other box off the relay. If those rules are missing or out of order
(for example a VM set up for other ports),
CuliBox refuses to start a boxed session and tells you to run
`culibox box setup -recreate`; it checks them again on every boxed spawn.

An app step that reads GitHub asks the broker through the same relay. This was not verified on a Mac.

Egress control for every macOS box was verified on a Mac (macOS 14, colima 0.8.1) on 2026-11-02: bound and unbound boxes are fenced, a box's proxy token is refused when used from another box, boxes cannot reach each other, and direct, DNS and Mac loopback connections are blocked.

What this means for an unbound profile:

- No git over ssh and no other port than 443: the only way out is an HTTPS
  CONNECT through the proxy.
- No DNS for external names inside the box. The proxy resolves the name.
- A tool must honour `HTTPS_PROXY` (CuliBox sets it, and `NODE_USE_ENV_PROXY=1`
  for Node). A tool that ignores it cannot connect.
- Private and internal addresses are refused unless a binding's `egress` entry
  opts in for one exact host (see [Self-hosted services](STATIC-TOKENS.md#self-hosted-services)).

These limits are the same as on Linux and are not configurable.

- Run `culibox box setup -recreate` when doctor asks for it (what an upgrade
  keeps and how to go back: [Upgrading](UPGRADING.md)). The rules live in the
  VM's provisioning, so an existing VM keeps the rules it was set up with until
  it is recreated. When they differ from what this CuliBox writes, `culibox doctor`
  fails "box VM config" (and "box VM firewall" while the VM runs) and every boxed
  spawn is refused. Like any recreate, it refuses while a box is running unless
  you add `-force`, and CuliBox must be restarted afterwards.
- The egress network uses the fixed subnet `172.29.72.0/24` inside the VM. A
  network of that name that is open, that lets boxes reach each other, or that has
  another subnet or gateway is refused, with a message that suggests
  `docker network rm`. `culibox box setup -recreate` deletes the VM, so its
  networks and rules come back fresh. Then restart CuliBox.
- The relay container has no restart policy. After a VM restart the next boxed
  session checks the firewall rules and starts it again, so that spawn can be
  a little slower than later ones.
- A box that fails its egress check is removed and recreated on the egress
  network when it is idle. If it still runs sessions, the next spawn into it is
  refused ("started before egress control (or failed its egress check)") until you
  end them: the refusal offers **End N sessions…**, with one confirm.
- A tool that ignores `HTTPS_PROXY` cannot connect, by design: there is no
  direct route to fall back on. A connection that fails with a timeout, not a
  clear error, is usually such a tool.
- Denials show in the steer rail's egress row for the session ("N denied since
  start") and, with host and time, in the `egress_audit` table of `audit.db` in
  the data directory.

### Token binding

The relay and CuliBox's proxy and broker on your Mac first prove to each other
that they hold the same secret, without sending it: each side answers a fresh
random challenge from the other with a keyed hash of it (HMAC-SHA256). Until the
listener has answered correctly the relay sends nothing else, no header and no
byte from the box, and it gives up after 5 seconds. Then it sends a header
(PROXY protocol v1) naming the box's own address. The proxy and the broker
accept a connection only when the relay's answer is right and the header names
an address inside the box subnet other than the gateway, so a box's token is
refused when another box presents it. Any other connection is closed without a
response, and CuliBox's log counts such refusals at most once a minute.

On a Mac this binding is weaker than on Linux for a process running as you, so it matters more for an acknowledged full-access `sso_direct` connection ([SECURITY.md](SECURITY.md#known-limits)): a box token that leaks to such a process gets the permission set's full access.

The secret is 32 random bytes in `relay2.secret` in the data directory, readable
only by you. CuliBox creates it on first start, keeps it across restarts, and
hands it to the relay container through its environment, never on a command
line. Another user account on the same Mac therefore cannot write a header the
proxy or the broker accepts, and a process that
takes one of CuliBox's ports while CuliBox is stopped or restarting gets only
the relay's random challenge: no header, no token and nothing a box sent.
Measured on a Mac (macOS 27.2.1, colima 0.10.3): a second macOS account could not
read `relay2.secret`, its forged header lines were closed, and an impostor on the
broker's port received only the challenge.

This is still weaker than on Linux, where the box is known from the socket a
request arrives on. A process running as you can read the secret, and with a
token taken from a box its requests then count as that box's; such a process is
inside your trust boundary anyway. Anything that can read your Mac's loopback
traffic (root, or any account allowed to capture packets, for example through
Wireshark's ChmodBPF) sees the session tokens and everything sent after the
handshake in cleartext. It does not see the secret, and what it sees does not
let it open a connection that the proxy or the broker take for the relay's.
Loopback traffic is not encrypted, though, so treat such an account like root:
it may be able to tamper with a connection that is already open. A process under
any account can still open connections that take up the proxy's and the
broker's shared connection slots until they time out; that can delay or drop
boxes' connections (the relay gives up on one after 5 seconds), not impersonate
them.

The handshake proofs bind the port, not the address. That is enough only while
the box VM's host agent (lima, under colima) dials CuliBox at `127.0.0.1`. If it
dialed another address, a process bound to that address could sit between the
relay and CuliBox's listener, and the listener would answer the relay's
challenge through it. Such a process would see the session tokens and the rest
of the stream, and could alter it. Only protecting the stream after the
handshake would close that, and CuliBox does not. On a Mac it was measured that
the host agent's connections to the broker and egress ports come from `127.0.0.1`
only.

CuliBox checks the VM's firewall at every boxed spawn: the relay's INPUT rules,
the gateway DROP, and that no DOCKER-USER rule passes TCP (so no container on the
VM's default Docker network, outside the egress network, reaches the broker's
port without the relay). If the check fails, `culibox doctor` fails "box VM
firewall" and boxed spawns are refused until you run `culibox box setup -recreate`.

The credential broker accepts a session's token only from the box that session
runs in. On macOS it compares the address in the relay's header with that box's
address on the egress network. The address comes from docker (the VM's docker),
is kept in a cache the egress proxy shares, and is looked up again at most every
10 seconds when a request does not match. If the broker cannot find out, it
refuses. On Linux each bound box has its own broker socket, so the box is known
from the socket the request arrives on.

A token presented from any other box, bound or unbound, is refused with the same
message as any other refusal and audited as `denied_box`. An unbound box on macOS
can open a connection to the broker, but its address never matches a bound
session's box, so its requests are refused. The broker and the egress proxy each cap the
connections they hold open, in total and for any one box, and close idle ones. A refusal for the wrong box can take as long as the lookup timeout
(5 seconds) when docker is slow. That delay is a liveness hint only: a token
that does not verify already gets a different refusal (401) from a valid token
presented from the wrong box (403).

What stays: sessions that share a box (the same profile and binding) can read
each other's token; code planted into the owning box, for example through a
shared workspace, runs with that box's access; a process running as you on your
Mac that holds a session's token, and an account that can read loopback traffic
(see above); a process that receives the relay's connection on an address
other than `127.0.0.1` could sit in the middle, because the proofs bind the port
and not the address (see above; the host agent was measured to dial
`127.0.0.1`); a container on the VM's host network or another process in the VM,
which reaches the Mac's loopback through the VM's own OUTPUT path (the DOCKER-USER
rules do not apply there) and so can connect to the broker's port, but cannot pass
the handshake without the relay secret; and while CuliBox does not hold its ports, boxes cannot reach the
proxy or the broker.

While CuliBox is not listening on its ports (stopped, restarting, or its
listeners refused to start, for example because `relay2.secret` could not be
loaded or a port could not be bound), boxes cannot reach the proxy or the
broker, and whatever else holds those ports gets only the relay's challenge. If
another process holds one of the ports, CuliBox's log or the spawn refusal says
so and names the command that finds it (`sudo lsof -nP -iTCP:<port> -sTCP:LISTEN`;
without `sudo`, `lsof` does not list another account's process);
the broker stays off until CuliBox restarts, and the proxy tries again at the
next boxed spawn.

### Bindings on Host

A host session of a profile with bindings gets them as its default credentials,
not a limit (see [Security](SECURITY.md#known-limits)). It runs on the Mac
itself, so it does not use the relay, the VM or the broker's TCP port: the
broker serves that one session on a unix socket at
`<data directory>/broker/h/<12 hex>/s` (the data directory is
`~/.local/share/culibox` unless you moved it), in a folder only you can open.
A unix socket path is capped at 103 bytes on macOS (107 on Linux). With the
default data directory the path is far shorter; a long custom data directory
makes the Host start fail with the path and the cap in the message, and you
shorten the directory. The helpers need no `node`: they run the `culibox`
program, also under the LaunchAgent.

[`culibox env`](STATIC-TOKENS.md#in-a-script-without-a-session) has one more
socket, `<data directory>/broker/cli/s`, under the same 103-byte cap. Values
from the store come through CuliBox, which holds the Keychain key, as for
sessions. Without a box layer (no colima or Docker), the broker runs for Host
sessions and `culibox env` only and opens no TCP port. The page's AWS sign-in
works there. The page offers no write window there, and a request for one
through the API is refused: write windows need boxes.

When a Host session uses this machine's login for a kind (GitHub or AWS),
CuliBox sets and strips nothing for that kind. So `osxkeychain`, a
Keychain-backed `gh` and your `~/.aws` (SSO cache included) apply. What a
daemon started by launchd passes to the session follows `base: login`.
Detection decides the GitHub default only. CuliBox starts GitHub on your login
when it detects one (a `gh` login with a `user:` in `hosts.yml`, `GH_TOKEN` or
`GITHUB_TOKEN`, or `~/.git-credentials`), and on the project's binding
otherwise. AWS always starts on the binding, whether or not this machine has a
profile in `AWS_CONFIG_FILE` or `~/.aws/config`, until you pick your login.
It does not detect a GitHub credential that lives only in a git credential
helper (Apple git's `osxkeychain`, Git Credential Manager), SSH keys, or AWS
from environment variables or a credentials file alone. For those the default
is the binding, and `osxkeychain` does not apply until you pick your login:
under **Change** on the Host card (desktop; the phone has no Change and starts
with the default its Host lines show), pick "your login" for the kind, or send
`host_own_login` from the API. A GitHub binding also sends `git@github.com:`
remotes over HTTPS through the binding, so a push that relies on an SSH key
needs "your login" too.
Bindings on Host, and your own login on Host, have not been verified on a
Mac yet (see the Mac test guide, sections 31 and 47). `culibox env`, the
helpers without `node` and the broker without a box layer have not been
verified on a Mac either.

### In-place guard

A box started in place runs only in a folder that is not a git repo. A git
repo, or a folder inside one, boxes as a private copy (see
[Clone mode](CLONE-MODE.md#a-git-repo-boxes-as-a-private-copy)). A box started
in place sees the workspace root's `.claude/` and any top-level `CLAUDE.md`,
`CLAUDE.local.md`, `AGENTS.md` or `.mcp.json` read-only, as on Linux. The git
parts of the guard (the read-only `.git`, and the refusal of submodules,
`core.worktree`, a git config `include`, and so on) stay in the code for now as
a second line of defence. A folder that is not a repo does not reach them; a
shell started inside a private copy (which is a git repo) does. What
the guard covers and what it does not is in
[Security model](SECURITY.md#known-limits).

- The private copy's location must be inside a read-write VM folder (see
  [VM folders](#vm-folders)). `culibox init` adds `~/box-clones`, the folder of
  the dialog's default location (see
  [What `culibox init` does](#what-culibox-init-does), step 7). For a location
  the VM cannot write, the copy dialog says so under the copy's size, before you
  start, names the folder and the step that fixes it, and keeps Start off: add
  the folder read & write in Settings › VM folders and apply it, apply a folder
  that was added but not applied, or pick a location outside a read-only folder.
  The refusal of a git folder in place and the copy dialog are not yet tested on
  a Mac.
- A linked worktree's `.git` file is no longer locked: a worktree is not boxed
  in place, so that lock is not reached. The measurements below that name a
  worktree's `.git` file were made before this change.

- A hooks or git path through a folder that is a workspace folder under another
  path: on Linux CuliBox reads the mount table to recognise a bind mount of one
  and guards it like the workspace path. macOS has no bind mounts by default (no
  nullfs), and a FUSE mirror such as bindfs is its own filesystem, so CuliBox
  reads no mount table there and does not recognise such a mirror: hooks under
  it are not made read-only.

- Measured on a Mac (colima 0.8.1, virtiofs, workspace under the home) for
  `.git`: writes, config edits, renaming `.git` or `hooks`, a new hook and a
  write through a symlink are refused in the box, and the Mac copy does not
  change. A read-only mount of only `.git/hooks` does not hold, which is why the
  whole `.git` is mounted. The other guarded names use the same read-only mount
  and have not been measured separately on a Mac yet.
- Another spelling of a guarded file's name (measured on a Mac, 2026-11-10): a
  macOS volume ignores case by default, so `claude.md`, `.MCP.JSON` or `.GIT`
  is the same Mac file as `CLAUDE.md` or `.mcp.json` (or a worktree's `.git` file),
  while the read-only mount in the box covers only the one spelling. Through
  another spelling the box could change the Mac file. The guarded directories
  (`.git/`, `.claude/`, the hooks directory) hold under every spelling.
- So the guarded files are also **locked on the Mac while the box runs**. On a
  case-insensitive volume, before a box started in place starts, CuliBox sets
  the user-immutable flag (`chflags uchg`) on each guarded single file there
  is: `CLAUDE.md`, `CLAUDE.local.md`, `AGENTS.md`, `.mcp.json` and, in Desk, the marker `.culibox-desk` (never a
  directory; a worktree's `.git` file was locked too, before a worktree stopped
  being boxed in place). Measured on a Mac (2026-11-11):
  with the flag set, nothing in the box or the VM can write, truncate, remove,
  rename, replace, chmod, touch or hard-link the file, or clear the flag,
  through any spelling. A case-sensitive volume is not locked: it does not need
  it.
  - What the locks do not cover: folders (`.claude/`, `.git/`, the hooks
    folder, Desk's `guides/`) and every guarded file on a case-sensitive volume
    are not locked, so replacing one on the Mac while a box runs is not
    stopped. The check that warns about a replaced guard runs on Linux only, so
    a Mac shows no warning while sessions run. The next session into that box is
    still refused: before it reads the box's mount table, the box VM looks the
    guard's path up, which should drop the mount of a replaced file or folder,
    and a guard whose mount is gone, or no longer shows what the Mac has at that
    path, is refused. Whether the VM's read-only mount drops, on that lookup or
    at all, when the Mac path is replaced has not been measured.
  - When: from before the box starts until the box is gone. The box is removed
    as soon as its last session ends (instead of idling for `box_idle_ttl_seconds`),
    because what a session started in it can outlive the session; the files are
    unlocked right after. Several sessions or boxes in the same folder share the
    lock, and it is lifted when the last one is gone. The lock is the file's,
    so two spellings of one folder (`~/code/Repo` and `~/code/repo`, two boxes)
    share it too.
  - If a file cannot be locked (you do not own it, or it cannot be opened), the
    spawn is refused and the message names the file. Fix the file, remove it,
    or use a clone-mode profile. A volume that has no such flag (exFAT, a
    network share) is refused with that reason: use a clone-mode profile there.
  - A box runs in place only over locks CuliBox set itself. If a guarded file
    is locked already and this CuliBox did not lock it (you did, another
    CuliBox instance with its own data folder did, or an earlier run whose
    lock records were lost), the spawn is refused and the message names the
    file. CuliBox never clears a flag it did not set. So two CuliBox instances
    on one Mac never box the same folder in place at once: the second is
    refused until the first's box is gone (its lock would otherwise be lifted
    under the second's box). End the other box, unlock a file you locked
    yourself with `chflags nouchg`, or use a clone-mode profile.
  - The cost: while the session runs you cannot edit those files on the Mac,
    and `git checkout` (or a branch switch) exits 0 but prints `unable to
    unlink old 'CLAUDE.md'` and leaves the file with its old content, shown as
    modified. End the session first, or use a clone-mode profile.
  - Unlocking a file by hand (`chflags nouchg CLAUDE.md`) while the session
    runs reopens the gap: the box can then change it through another spelling.
  - The locks are recorded in `inplace-locks.json` in the data folder, so a
    crash or a Mac restart does not leave them behind: CuliBox lifts the ones
    whose box is gone when it starts (and when the box VM starts). `culibox
    doctor` lists the files locked now and any left behind, with the
    `chflags nouchg` line to lift one by hand. The session's side panel says
    which files are locked. If you move or rename the folder while a session
    runs, CuliBox no longer finds the files there: unlock them by hand
    (`ls -lO` shows `uchg`). A file on a disk that came back with another
    device number (an external disk after a restart) is not unlocked on a
    guess either: doctor lists it with the line to unlock it. If the records
    file cannot be read, CuliBox keeps it as `inplace-locks.json.unreadable`
    and starts with none: a file it had locked stays locked, and a spawn in
    its folder is refused naming it, until you unlock it. Records written by
    a newer CuliBox are left as they are, and every in-place box that needs a
    lock is refused until you run that CuliBox, or stop CuliBox, restore the
    pre-upgrade backup and start it again (it reads the records only when it
    starts).
    End the in-place sessions under the newer CuliBox before you roll back,
    and afterwards check that no guarded file is left locked (steps 0 and 5 of
    [Rolling back](UPGRADING.md#rolling-back)).

### Context paths

`context_paths` (see [Reading other repos](CONTEXT-PATHS.md)) makes the same
check as on Linux that the mounted path is the one that was checked, with the
identity read a different way. An inode number on the Mac is not the one the
box sees through the VM's file share, so on macOS the identity is read inside
the VM, by a short script run over one `colima ssh` per boxed spawn (the same
script reads the workspace, see [Workspace identity](#workspace-identity)). It
enters the parent directory (`cd -P`) and refuses unless that directory's real
path is the listed parent, so a symlink in any parent is refused. It then
reads the last component inside that directory with one `lstat` (type and
identity together) and refuses a symlink, a FIFO, a socket, a device or anything
else that is not a directory or regular file. It is a shell script (`cd -P`,
`pwd -P`, `stat`), not the descriptor walk Linux uses, and a real directory
moved into place before it reads is taken as the path you listed.

- Measured on a Mac (colima 0.8.1, virtiofs): the device and inode the VM
  reports for a path are the ones the box's bind mount shows, and are stable
  across repeat reads.
- Tested only on Linux, with dash and GNU coreutils like the VM's: the script against a
  parent directory flipped between a directory and a symlink, and against the last
  component exchanged for a FIFO or a symlink, each in a loop.
- Measured on a Mac (macOS 27.2.1, colima 0.10.3, 2026-11-10): `colima ssh` passes
  the script to the VM unchanged (if it did not, every boxed spawn would be refused,
  not let through), the script works on the VM itself, and the device and inode it
  reports for a listed directory are the same before and after a VM restart. The
  read adds 56 to 76 ms (median) to a spawn.

### Program folders

A [program folder](CONTEXT-PATHS.md#program-folders) uses the same VM share and
the same identity read as a context path. Share it, or a folder above it, in
Settings › VM folders (read-only is enough) and apply the change. You can add a
folder to the Library before that: its Library row says that a box can't read
it, and sessions start without it. A program built for macOS does not run in a
box, and the add step says so. A folder mounted inside a program folder is
noticed on a Mac only when it is on another disk. Two spellings of one folder
name, in upper or lower case or in the two Unicode forms of an accented letter,
count as one folder when CuliBox checks that no box works in a program folder.
The same holds for your home, the credential and system folders and CuliBox's
own folders, and for two boxes that may not work in one folder. This is tested
with a stand-in for such a disk, not yet on a Mac.

### Tools

[Tools](FEATURES.md#tools) work on a Mac as on Linux, with these differences.
The download is the Linux file for the box VM's processor, it is unpacked in a
container in the VM, and the store stays on the Mac, shared with the VM
read-only. Until the VM has that folder, boxes start without their tools and say
"needs a box VM restart first": press Apply in Settings › VM folders. Installing
and running a tool is not yet verified on a Mac.

On a Mac an install does not check or watch the box VM's own disk, as it does
with Docker's disk on Linux. The unpacking still has its own size and time
limits. If the VM's disk is nearly full, an install can fill it, and other boxes
in the VM then fail to write: look at the Disks row (a card on a phone) in Settings › Health first.

### Workspace identity

When a box starts, CuliBox checks that the workspace mount shows the folder
that passed the checks, and, for a box it creates, that each in-place guard
shows the file or directory it was derived from (see
[Security model](SECURITY.md#known-limits)). As with context paths, the
identity is read inside the VM, because an inode number on the Mac is not the
one the box sees. The workspace is read by the context-path script, in the same
single `colima ssh` per spawn, so every boxed spawn makes one, with or
without context paths. For a box CuliBox has just created, the comparison
runs inside the box, before the agent starts, as one `docker exec`. A box
that is already running (reused) runs nothing inside it: a second
`colima ssh` looks each checked path up in the VM, so the VM notices a path
replaced on the Mac, then prints the VM's mount table and the box's, and
CuliBox compares the box's mounts from them. The time of that second read is
not measured yet.

- The host's own reading of the workspace folder, the one the folder opened to
  derive the guards is compared with, follows no link in any part of the path
  (one `open` with `O_NOFOLLOW_ANY`, macOS 11+), so a folder above the workspace
  swapped for a link between resolving the folder and that reading is refused.
  It needs read permission on the workspace folder itself.
- A real folder moved into place before the VM reads it is taken as the path you
  listed: the VM read says what is at the path when it runs, not what was
  there when the folder passed the checks. Only a link is caught. A change after
  that read, up to the box's own mount, is caught by the comparison inside the
  box.
- A box that failed a check and could not be removed is never reused as it is:
  the next spawn removes it again first, and is refused while it cannot.
- A workspace reached by another spelling of its name (another case, or the
  composed and decomposed forms of an accented letter) started on a Mac with the
  identity equal to that of the real folder, and was not refused (measured on
  2026-11-10, colima 0.10.3). The script compares the path as given with the
  real path, so a spelling it does not accept is refused, not let through: open
  the folder by its exact name, as `ls` shows it, if that happens.
- Measured on a Mac (M2 mini, colima 0.10.3, 2026-11-10): the workspace read and
  the comparison add a median of 0.32 s to a plain boxed spawn (Linux: 0.11 s).
  The read is bounded at 10 s, so a wedged `colima ssh` stalls other spawns for
  that long at most; a read that takes longer is refused, and spawning again
  retries it.
- Measured on a Mac (macOS 27.2.1, colima 0.10.3, 2026-11-10): the identity the VM
  reports for the workspace and for the guards is the one the box shows. On APFS
  (2026-11-14), a workspace under a symlinked parent starts, and when a parent was
  swapped for a link while spawns ran, 7 of 8 spawns gave a box whose folder
  matched the identity checked, and 1 was refused. Not measured: that the `O_NOFOLLOW_ANY` open
  refuses a link in each position of the path.
- Tested only on Linux, against a stand-in for the VM read: the order of the
  read and of the box's creation, that the workspace is first in it, and the
  refusal and removal of a box whose mount changed.

## Start over or remove CuliBox (macOS)

CuliBox has no uninstall or reset command, on purpose. This is the manual way on a Mac, in an order that does not lose work by accident. **Start over** keeps the `culibox` program and deletes everything it stored on this Mac (steps 0 to 6, then `culibox init`). **Remove CuliBox** does steps 0 to 7. What you applied in AWS for apps that run without a sign-in is not on this Mac: only step 0 removes it. What you lose, what to copy first, and the clone-mode warning are in [INSTALL.md](INSTALL.md#what-you-lose-and-what-to-copy-first); read that first, because a private copy can hold work that never reached your repo. The Linux procedure is [Start over or remove CuliBox](INSTALL.md#start-over-or-remove-culibox); the Mac differs in the VM (it holds the box containers, network and images), the login Keychain, the LaunchAgent and the socket folder. On a Mac, deleting the VM removes the box images too, so a start over downloads the image again.

### More than one CuliBox on this Mac

An instance is one data folder plus the config it reads, and you can have several (for example a main instance in the old `~/.local/share/agent-box` folder with its VM, and a second one under `CULIBOX_HOME`). Removing one must leave the others whole, so read this before you set any variable below. The rules, stated once; the full version, with the Docker parts that do not apply on a Mac, is [More than one CuliBox on this machine](INSTALL.md#more-than-one-culibox-on-this-machine):

- **Which instance you are removing** depends on how you start it:
  - *Default:* plain `culibox serve`, with no `CULIBOX_HOME`, no `AGENT_BOX_HOME` (the older name, still honoured) and no `-config`. Its data root is `~/.local/share/culibox`, or on an install from the agent-box days that keeps a box VM, the real folder `~/.local/share/agent-box` (a Mac with a VM does not move it; see [From agent-box](UPGRADING.md#from-agent-box)). It reads `~/.config/culibox/config.json` or `~/.config/agent-box/config.json` when the data root holds no `config.json`.
  - *Env root:* `CULIBOX_HOME` or `AGENT_BOX_HOME` is set. That folder is the data root, always, even when `~/.local/share/agent-box` is a real folder: that folder is another instance's (usually the main one, with its VM and its live Keychain key), so never touch it. The `~/.config` config files are not read.
  - *`-config FILE`:* that file is the config and the `~/.config` files are not read. Without `data_dir` in the file the state goes to the data root, which is then the default (or env) instance's folder, so a second instance must set `data_dir`; the folder in `data_dir` is the whole instance.
- **Belongs to one instance, remove only yours:** its data folder (with its `vm/` and `docker/`), its config file, its colima profile `agent-box` (each data folder has its own colima home), its socket folder, and its Keychain items (the store key, and any key of apps that run without a sign-in, all named by its data folder's path).
- **Shared, remove only with the last instance, or after checking:** the LaunchAgent (one per user, with a fixed label; it runs whichever instance installed it, so open `~/Library/LaunchAgents/dev.culiops.culibox.plist` and check that the `CULIBOX_HOME` and `-config` it names are the instance you are removing before you uninstall it), the two `~/.config` config files, the binaries, and the **legacy Keychain item** (service `agent-box-store`, account named by the path `~/.local/share/agent-box`): it is the live store key of any instance whose data root is a real `~/.local/share/agent-box` folder.
- **Every `culibox` command in the steps** must run the way you start that instance: with its `CULIBOX_HOME` or `AGENT_BOX_HOME` in the environment, and with its `-config FILE` after the subcommand (`culibox box stop -config FILE`, `culibox doctor -config FILE`, `culibox service uninstall -config FILE`, `culibox clone fetch -config FILE PROFILE BRANCH`). Without them the command acts on the default instance, or on whichever instance the `CULIBOX_HOME` already exported in your shell names; for the default instance run `unset CULIBOX_HOME AGENT_BOX_HOME` first.

### Where a Mac keeps things

Two folders matter. The **data folder** `<R>` holds the state, including the VM: `data_dir` from `config.json` when set, otherwise the data root. The **data root** `<ROOT>` is the folder named in the rules above. `config.json` is read from the data root (or the `~/.config` fallbacks, or the `-config` file) even when `data_dir` points elsewhere, so with `data_dir` set and no `-config` the two are different folders and both are CuliBox's.

| What | Where (macOS) | Step |
|---|---|---|
| Clone-mode copies | Each clone profile's folder (`default_cwd`, by default `~/box-clones/<profile>`). Not inside the data folder. `<R>/clone-dirs` records folders CuliBox tried to use as a copy, which can include a folder of yours that it refused (see step 1). | 1, 6 |
| LaunchAgent | `~/Library/LaunchAgents/dev.culiops.culibox.plist`, label `dev.culiops.culibox`, in your `gui/<uid>` domain | 2 |
| Box VM | The colima profile `agent-box`, in CuliBox's own colima home `<R>/vm` (lima's folder for it is `<R>/vm/_lima/colima-agent-box`), with a docker config in `<R>/docker`. Every box container, the egress network (`agentbox-egress-<instance>`), the relay container (`agentbox-relay-<instance>`) and the box images are inside it. | 3 |
| Store key | A login Keychain item: service `agent-box-store`, account = the first 16 hex characters of the sha256 of the data folder's real path. After a data folder move from the agent-box name there can be a second, stale item, named by the old path. | 4 |
| Keys of apps that run without a sign-in | Login Keychain items, only if you set this up: service `culibox-unattended-<hash>`, with the same hash as the store key's account; one item for each setup. | 0, 4 |
| Socket folder | `/tmp/agent-box-<uid>-<hash>`, where `<hash>` is the first 8 hex characters of the sha256 of the data folder's path (unless `abduco_socket_dir` is set). Only live session sockets. | 5 |
| Desk | `~/culibox` for the default instance, `~/culibox-<8 hex characters>` for any instance started with `CULIBOX_HOME` or `-config`, or the folder `<R>/desk.json` names. Your notes folder: no step deletes it, and `desk.json` in `<R>` goes with the data folder. See [Desk in INSTALL.md](INSTALL.md#where-culibox-keeps-things) | none |
| Config | `config.json` in the data root; for the default instance also `~/.config/culibox/config.json` and `~/.config/agent-box/config.json` (under an absolute `$XDG_CONFIG_HOME` when set); or the `-config` file | 6 |
| State | In `<R>`: sessions and their records, `boxstate/`, `accounts/`, `store/`, `audit.db`, `backups/`, `apps/`, `unattended/`, `service.log`, the VM's `vm/` and `docker/`, caches | 6 |
| Binaries | `~/.local/bin/culibox`, `culibox.prev`, `abduco`, `abduco.prev` (or the `--prefix` you gave `setup.sh`) | 7 |

If `config.json` sets `profiles_path`, `abduco_socket_dir` or `analytics.db_path`, those files and folders are CuliBox's too and can sit outside `<R>`; read the config before you delete it.

CuliBox never edits your docker contexts, `~/.ssh/config`, `~/.colima` or your own Keychain items, and the commands below do not either. `~/Library/Caches/colima` is colima's own cache, shared with your own colima VMs: leave it alone.

### The steps

Apply the rules above to every `culibox` command below. The shell commands are written for `zsh`, `bash` and `sh`. Paste them without adding comments: the `zsh` that macOS gives you does not treat a trailing `#` as a comment, so a pasted note can run as part of the command. Every command that deletes or changes something names its variable as `"${R:?}"` (or `ROOT`, `RP`, `ROOTP`, `XDG`; the socket folder line uses `[ -n "$R" ] &&` instead), which stops that one command when the variable is unset or empty; this works in `sh`, `bash` and `zsh` (measured with `zsh`, `bash` and `dash`: in a script they stop the shell). When one fails in a pasted block, `zsh` with bracketed paste, which macOS Terminal and iTerm2 turn on by default, skips the rest of the pasted block, and `bash` skips only that line: fix the variable and paste the block again. Inside `$(...)` the substitution comes out empty instead, which is why `keychain_rm` below refuses an empty path.

Set `R` (the data folder) and `ROOT` (the data root) once, from the rules above:

- **Default instance:** first run `unset CULIBOX_HOME AGENT_BOX_HOME` in the shell you use for these steps, so that no `culibox` command acts on an instance you keep. `ROOT` is `$HOME/.local/share/agent-box` when that path exists and `$HOME/.local/share/culibox` does not exist, is an empty real folder, or is the same folder as `agent-box` under another name (for example a link to it). The one exception is the link a move leaves: when `agent-box` is a link to the real folder `culibox`, `ROOT` is `culibox`. In every other case `ROOT` is `$HOME/.local/share/culibox`. `R` is the same folder unless `config.json` sets `data_dir`, and then it is that folder. The `data dir` row of `culibox doctor` (run with the variables unset) prints `R`; with no `data_dir`, trust it over this rule if they differ. The row is missing when the config fails to load.
- **Env root:** `ROOT` is your `CULIBOX_HOME` (or `AGENT_BOX_HOME`) folder. `R` is the same unless `config.json` sets `data_dir`. Skip the link and `~/.config` commands in step 6 and the second `keychain_rm` in step 4.
- **`-config FILE`:** `R` is the `data_dir` in the file, and `ROOT` is the same folder (`ROOT="$R"`), because the data root is not part of this instance. Skip the link and `~/.config` commands in step 6 and the second `keychain_rm` in step 4, and delete the config file yourself.
- **`-config FILE` with no `data_dir`:** this is not an instance of its own. Its state, VM and Keychain item are the default (or env) instance's, shared with that instance, so the steps below would delete that instance's data too. Remove only its LaunchAgent (step 2, with `-config FILE`, if the LaunchAgent runs it) and the file (`rm -f -- FILE`), and stop there. To delete the data as well, remove the instance whose data root it uses, by the rules above.

For example, the default instance with no `data_dir`:

    R="$HOME/.local/share/culibox"
    ROOT="$R"
    ls -ld "${R:?}" "${ROOT:?}"

Check that what `ls` prints is the instance you mean to remove, and not one you keep.

**0. Only if you let apps run without a sign-in: turn that off first, while CuliBox still runs.** As in [INSTALL.md](INSTALL.md#the-steps) step 0: press *Turn off* on each such connection and setup, then run `terraform destroy` in the folder of each file. Without this, the key stays in your login Keychain and AWS goes on trusting its certificate for up to two years.

**1. Bring clone-mode work home.** As in [INSTALL.md](INSTALL.md#the-steps) step 1: **Bring work home now** or `culibox clone fetch <profile> <branch>` for each branch that is not home, and commit or copy out uncommitted files. Do not run `git` inside a copy. `cat "${R:?}/clone-dirs"` lists the folders CuliBox recorded, but it writes a folder there before it makes the copy and keeps it listed when it refuses an existing folder that is not a copy, so the list can hold a folder you made yourself. Never delete the listed folders as a set: delete a folder (step 6) only when it is the copy shown on a clone profile's page, whose origin is that profile's `clone_of`.

**2. End sessions, then stop CuliBox and the LaunchAgent.** End every session in the web page (`⋯` menu, **End session…**): sessions survive a stop. Run `culibox doctor` while CuliBox still runs; it must show no `in-place locks` row. If it does, a boxed session still holds a file locked in one of your folders: follow step 0 of [Rolling back](UPGRADING.md#rolling-back) before you go on. Then, only if the LaunchAgent runs the instance you are removing (see the rules above), unload it and remove its plist:

    culibox service uninstall

If you start CuliBox by hand, press Ctrl-C in its terminal. `culibox service status` exits 3 when there is no service, even while a `culibox serve` you started by hand still runs, so check the processes instead:

    pgrep -u "$(id -u)" -fl culibox
    pgrep -u "$(id -u)" -x abduco

Both should print nothing for your instance. The first command also lists other programs that only have `culibox` in their command line, such as an `abduco` or an editor: those are not a CuliBox. Where the program itself is `culibox`, read what follows it. `culibox serve`, or `culibox` with only flags, is a CuliBox still running (check that it is not one you keep, then stop it). `culibox host-helper …` is not: it belongs to an open Host session (an `agentbox-env` command, a `gh` call, a token MCP server), so go back to the start of this step and end that session. Any other word, such as `box setup`, `clone fetch` or `upgrade`, is a command still at work: let it finish. An `abduco` line is a session still alive (go back to the start of this step); another instance's sessions and another program of yours called `abduco` also show up. If the `culibox` binary is already gone, do by hand what `uninstall` does, again only for your instance's LaunchAgent:

    launchctl bootout gui/$(id -u)/dev.culiops.culibox
    rm ~/Library/LaunchAgents/dev.culiops.culibox.plist

CuliBox is stopped now, so this is the moment to copy what you want to keep.

**3. Delete the box VM, and only that profile.** `culibox box status` lists the boxes. `culibox box stop` stops the VM and refuses while any box runs; if it refuses only because idle boxes are still up, and you ended every session, `culibox box stop -force` is safe. Then check what else lives in CuliBox's colima home. Only run these when `$R/vm` exists: colima ignores `COLIMA_HOME` when that folder is missing and would look at your own VMs in `~/.colima`. The commands set the same colima and docker folders as CuliBox and clear the three variables CuliBox clears (`LIMA_HOME`, `DOCKER_HOST`, `DOCKER_CONTEXT`), so nothing of yours is read or changed:

    [ -d "${R:?}/vm" ] && env -u LIMA_HOME -u DOCKER_HOST -u DOCKER_CONTEXT COLIMA_HOME="$R/vm" DOCKER_CONFIG="$R/docker" colima list

Expect one profile, `agent-box`. If a profile of your own is listed, **do not delete `$R/vm`** (nor `$R/docker`): a VM of yours lives in CuliBox's data folder and lima keeps absolute paths into it, so it cannot be moved. Delete only the `agent-box` profile below, and in step 6 delete everything else in `$R` except `vm` and `docker`. To delete the profile:

    [ -d "${R:?}/vm" ] && env -u LIMA_HOME -u DOCKER_HOST -u DOCKER_CONTEXT COLIMA_HOME="$R/vm" DOCKER_CONFIG="$R/docker" colima delete --profile agent-box --force --data

This stops and removes the `agent-box` VM, and `--data` also removes the VM's Docker data disk, where the box images, stopped containers and networks live (without it colima keeps that disk). The next `culibox box setup` pulls or builds the image again. Do not use `docker system prune` or `docker context` for this: the `docker` on your Mac is not the VM's. If only the VM is broken and you want to keep everything else, do not follow this section: run `culibox box setup -recreate`.

**4. Delete the store key from the login Keychain.** Do it before step 6, while the data folder still exists (the name is derived from its real path). It cannot be undone, and nothing in the store can be read afterwards; that is the point of starting over. Define a small function once. It refuses an empty path and an unexpected hash:

    keychain_rm() { [ -n "$1" ] || { echo "keychain_rm: empty path, nothing deleted" >&2; return 1; }; h=$(printf %s "$1" | shasum -a 256 | cut -c1-16); [ ${#h} -eq 16 ] && security delete-generic-password -s agent-box-store -a "$h"; }

Then the item for the data folder:

    keychain_rm "$(cd -P -- "${R:?}" >/dev/null 2>&1 && pwd -P)"

It prints the item it deleted. These commands name one service and one account, so they cannot touch another item. macOS may ask you to allow the change.

Then, **only for the default instance** (skip this for an env root or `-config` instance), the stale item an install from the agent-box days left under its old path when its data folder moved (the move never deletes the old item). **Skip it when `ls -ld "$HOME/.local/share/agent-box"` shows a real folder (`d`): that folder is another instance's data root and this item is its live store key**, which cannot be recovered once deleted. All these items share one service name and a hex account, so you cannot tell a live key from a stale one by looking at them in Keychain Access; do not delete them by hand. The guard in the command runs the deletion unless the path is a real folder (it runs when the path is a link or does not exist):

    P="$HOME/.local/share/agent-box"
    D="$(cd -P -- "$HOME/.local/share" >/dev/null 2>&1 && pwd -P)"
    { [ -L "$P" ] || [ ! -e "$P" ]; } && keychain_rm "${D:+$D/agent-box}"

It exits with status 44 and says the item is not found when there is none.

**Only if you let apps run without a sign-in:** *Turn off* (step 0) deletes their keys. Delete any that is left for this data folder:

    unattended_rm() { [ -n "$1" ] || { echo "unattended_rm: empty path, nothing deleted" >&2; return 1; }; h=$(printf %s "$1" | shasum -a 256 | cut -c1-16); [ ${#h} -eq 16 ] || return 1; while security delete-generic-password -s "culibox-unattended-$h"; do :; done; }
    unattended_rm "$(cd -P -- "${R:?}" >/dev/null 2>&1 && pwd -P)"

Each round deletes one item and prints it. It ends by saying that the item could not be found; any other message means that one is still there. For a data folder that has moved or is gone, give `unattended_rm` its old full path: the real path, without a slash at the end and without a link in it. The name of the item is made from exactly that text, so with any other spelling "could not be found" does not mean that the key is gone. To see the items of every CuliBox on this Mac, open Keychain Access, choose the keychain "login" and search for `culibox-unattended-`, or run `security dump-keychain | grep culibox-unattended-`, which prints names and no passwords. An item of another CuliBox that you keep must stay. Deleting an item does not stop a copy of the key: only disabling the trust anchor in AWS does that. These commands are read from the code and **not yet run on a Mac**.

**5. Delete the socket folder.** With every session ended it holds nothing. Skip this if you set `abduco_socket_dir`.

    [ -n "$R" ] && rm -rf -- "/tmp/agent-box-$(id -u)-$(printf %s "$R" | shasum -a 256 | cut -c1-8)"

**6. Delete the data folder, the data root, the link and the config.** `R` or `ROOT` can be a link: a legacy `~/.local/share/agent-box` that leads to another folder, or a `CULIBOX_HOME`, `AGENT_BOX_HOME` or `data_dir` that is a link. CuliBox uses such a link as spelled, and `rm -rf` on a link removes only the link, leaving the store, the account tokens, `backups/`, `audit.db` and the VM's `vm/` behind. So first find the real folders, in two new variables. `R` and `ROOT` stay as they are: the blocks below use them to remove the link itself.

    RP="$(cd -P -- "${R:?}" >/dev/null && pwd -P)"
    ROOTP="$(cd -P -- "${ROOT:?}" >/dev/null && pwd -P)"
    printf 'R     %s\nRP    %s\nROOT  %s\nROOTP %s\n' "${R:?}" "${RP:?}" "${ROOT:?}" "${ROOTP:?}"

`RP` and `ROOTP` are the folders the commands below delete. When `R` is a link, `RP` is the folder it leads to; otherwise it is `R` under its real name. Check that both are this instance's data, never your home folder or a folder you keep.

The next block deletes `RP`, which holds the box VM in `vm` and its docker config in `docker`, and then the link `R`, if it is one. **If step 3 listed a profile of your own, do not paste it**: it would delete your own VM. List the folder with `ls -A "$RP"` and delete each entry except `vm` and `docker` instead, and keep the link. Otherwise:

    rm -rf -- "${RP:?}"
    [ -L "${R:?}" ] && rm -- "${R:?}"

Then the data root, **only when `ROOTP` is a different folder from `RP`** (a `data_dir` instance). With a VM of your own, also skip these commands when `RP` is inside `ROOTP`, and delete the other entries of `ROOTP` by hand. When the two are the same folder, skip these commands: the first block already deleted it, or, with a VM of your own, you kept it on purpose:

    rm -rf -- "${ROOTP:?}"
    [ -L "${ROOT:?}" ] && rm -- "${ROOT:?}"

If `rm` stops with permission errors (a box's Go module cache is read-only), make what you are deleting writable and run the `rm` again. If you kept a VM of your own, never run `chmod` on `$RP` itself, which would change your `vm/` too: run `chmod -R u+w --` on each entry of `$RP` that you are deleting. Otherwise run `chmod -R u+w -- "${RP:?}"` (and the same for `"${ROOTP:?}"`).

Only for the **default instance**, the links a move or an older setup left and the `~/.config` config. A link goes with `rm` alone, no `-r` and no trailing slash. The second line removes `~/.local/share/culibox` only when it is a link that now leads nowhere (it led to the folder you just deleted); left behind, it would make `culibox init` fail. If you kept a VM of your own and `R` is the `agent-box` link, skip the first line: that link still leads to your VM's folder. Use an absolute `XDG_CONFIG_HOME` as CuliBox does, and `$HOME/.config` otherwise:

    [ -L "$HOME/.local/share/agent-box" ] && rm -- "$HOME/.local/share/agent-box"
    [ -L "$HOME/.local/share/culibox" ] && [ ! -e "$HOME/.local/share/culibox" ] && rm -- "$HOME/.local/share/culibox"
    case "$XDG_CONFIG_HOME" in /*) XDG="$XDG_CONFIG_HOME" ;; *) XDG="$HOME/.config" ;; esac
    rm -f -- "${XDG:?}/culibox/config.json" "${XDG:?}/agent-box/config.json"
    rmdir "${XDG:?}/culibox" "${XDG:?}/agent-box" 2>/dev/null

`rmdir` removes a folder only when it is empty; other files there are yours. For an instance started with `-config FILE`, delete that file yourself (`rm -f -- FILE`). Then, only after step 1 is done, and only for a folder that is the copy of a clone profile, each clone-mode copy folder you identified in step 1 (`rm -rf -- FOLDER`); after this nothing remembers that a box wrote in it. For a start over the config must go too: while a `config.json` is found in the data root, the `~/.config` folders or at `-config`, `setup.sh` treats the install as already set up and does not run `culibox init`, and `culibox init` starts from that file instead of a fresh one.

**7. Remove the binaries** (removing CuliBox only; with more than one instance, only with the last):

    rm -f ~/.local/bin/culibox ~/.local/bin/culibox.prev

Remove `abduco` and `abduco.prev` from the same folder only if `setup.sh` or a tarball put them there:

    rm -f ~/.local/bin/abduco ~/.local/bin/abduco.prev

Use the folder you passed to `--prefix` if you did. `colima`, `docker`, `abduco` and Claude Code that `culibox init` installed with `brew` are Homebrew's now: leave them, or `brew uninstall` the ones nothing else on your Mac needs.

To start over, run `culibox init` now (with the same `CULIBOX_HOME` or `-config` as before; it creates the VM and the store again).

### Reinstalling at the same path

The Keychain item is named by the data folder's path, so a new install at the same path uses the same item name. What to expect, read from the code and **not yet run on a Mac**:

- **You deleted the data folder and left the Keychain item.** `culibox init` (or `culibox store init`) finds no store, makes a new key and saves it with `security add-generic-password -U`, which replaces the old item's key. The old key is not reused and nothing mismatches. A new store can be set and read.
- **You deleted the Keychain item and kept the data folder.** The store can no longer be opened: CuliBox says the key for the store is gone, and that to start over you remove `<R>/store`, run `culibox store init` and add your tokens again.
- **You restore or move a data folder to a different path.** The item name changes with the path, so the old key is not found there. See "Restore into the same path" in [Rolling back](UPGRADING.md#rolling-back).

## Behind a TLS-inspecting proxy

Some company networks (for example Zscaler or Netskope) decrypt HTTPS and
re-sign it with their own root CA. Your Mac trusts that root, but the box VM
and the boxes do not, so `box setup` fails with errors such as `curl: (60)`,
`SSL certificate problem` or `x509: certificate signed by unknown authority`.
When it sees one, `box setup` prints a `HINT:` that usually names the root CA your Mac
sees for the failing host and the export command below with the name filled in
(it leaves those lines out when it cannot reach the failing host itself).

1. Export the root CA to a PEM file. `<Root CN>` is the name in the hint, or
   the root certificate's name in Keychain Access (usually under the System
   keychain, Certificates):

       security find-certificate -c "<Root CN>" -p > ~/culibox-ca.pem

2. Add it to `config.json`, with an absolute path:

       "extra_ca_certs": ["/Users/me/culibox-ca.pem"]

   A config file replaces the built-in defaults. If you have none yet, create
   `~/.local/share/culibox/config.json` (or `$CULIBOX_HOME/config.json`) with
   the defaults as well, or CuliBox refuses it for having no agents:

       {
         "bind_addr": "127.0.0.1:8899",
         "default_runtime": "host",
         "agents": [{"name": "claude", "bin": "claude"}],
         "extra_ca_certs": ["/Users/me/culibox-ca.pem"]
       }

   The `HINT:` prints this file, and its path, when no config exists.

3. Apply it. The VM's provisioning changes, so the VM must be recreated.
   `-recreate` drops the VM's images, so the image is pulled again (or rebuilt, as `box setup` does):

       culibox box setup -recreate

   It refuses while a box is running; add `-force` to end those sessions.

4. Restart CuliBox. `extra_ca_certs` is read at daemon start only, so a running
   `culibox serve` keeps the old list until you restart it (your sessions
   survive the restart and reattach).

`box setup` and `culibox doctor` then print one line per CA:

    PASS extra-ca: <subject> sha256:<fingerprint> expires <YYYY-MM-DD>

An expired CA (or one not yet valid) shows as `WARN extra-ca:` with the same
detail. It does not stop CuliBox, but trust through it will fail.

What the file may hold:

- Absolute paths to **certificate** PEM files only. A file with a private key
  in it is refused, so export the certificate, never the key.
- Each certificate must be a CA. A server certificate is refused.
- At most 32 certificates in total, and at most 1 MiB per file. Export the one
  root your proxy signs with, not your whole system trust store.

Trust a CA only if you trust its owner: **a trusted CA can read and modify all
TLS traffic inside the boxes.** Only whoever owns `config.json` can set it, and
`doctor` and `box setup` always list it, so it is never silent.

The CA is added to the image only while it builds and is removed before the
image is finished, so the image never trusts it: its effective trust store is
the stock one. (A locally built image still carries the public CA certificate in
an intermediate layer.) At run
time each box gets a read-only trust bundle (the image's own roots plus yours)
mounted over `/etc/ssl/certs/ca-certificates.crt`, and the usual variables
(`SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS` and the like) point at it. If you change
the list while a box with live sessions is running, new sessions in that box
are refused until the old ones end (on macOS, `culibox box stop` also ends them).

CuliBox's own HTTPS calls (release checks, downloads, sign-ins) use the Keychain's
trust. The exception: when `SSL_CERT_FILE` or `SSL_CERT_DIR` is set where CuliBox
starts, they trust only the certificates named there. The service that
`culibox service install` writes sets neither.

On Linux there is no VM. After a change, restart CuliBox; a box created after
that uses the new list, and the image build needs `culibox box setup -rebuild`. A registry pull (the release's published image, or a
`box_image` that is a `ghcr.io` digest) goes through the host's Docker daemon,
which uses the host's own trust store. CuliBox does not manage that: install
the proxy's root there (on Debian or Ubuntu, copy it into
`/usr/local/share/ca-certificates/` as a `.crt`, run `update-ca-certificates`
and restart docker). `box setup` prints this as a hint when a pull fails.

## Release verification

A release's darwin tarballs are built on Linux and are not run on a Mac by CI, so
each release starts with `⚠️ NOT yet verified on macOS` in its Platform status
block. The maintainers then check the published files on an Apple Silicon Mac and
record the result on the release, which rewrites the two darwin lines. The lines
you can see on a release (also explained in [docs/INSTALL.md](INSTALL.md#install-from-a-release-tarball)):

- **verified** (`✅`): both arches passed their tests and version check, arm64
  native and amd64 under Rosetta 2, and at least one manual check passed. No
  manual check failed.
- **partial** (`⚠️`): nothing failed, but the record is not enough to say
  verified: no manual check passed (none given, or all not applicable), or a
  darwin tarball or an arch result is missing.
- **failed** (`❌`): an arch's tests or version check failed, or a manual check
  failed. Do not use that build.

amd64 is checked under Rosetta 2 on Apple Silicon, not on Intel hardware, and the
record says so.

### Running the check (maintainers)

`scripts/macos-verify.sh <tag>` does the check. Run it on an Apple Silicon Mac (it
refuses anything else, and a Rosetta shell counts as Intel). You need:

- `gh`, logged in with write access to the release. Whether the download, view and edit steps work on a draft release is untested.
- `git` and Go. `cc` and `make` only for a release whose tarballs do not bundle abduco (before #317): the script then builds the pinned abduco from source.
- Rosetta 2: `softwareupdate --install-rosetta --agree-to-license`.

What it checks, in order:

1. Downloads the two darwin tarballs and `SHA256SUMS` from the release and checks
   the sums. Before any release code or binary runs it also checks that the tagged
   commit is reachable from `main` and, once the repository is public, that each
   tarball has a build attestation from the release workflow for this tag and
   commit. A mismatch or a failed check stops the script.
2. Clones the tag and runs `go test ./...` natively (arm64) and with
   `GOARCH=amd64`, which runs under Rosetta 2. Each run uses the abduco its tarball
   bundles; for a tarball without one it builds the pinned abduco from source. A
   bundled abduco that is not a regular file stops the script. A failing test run
   does not stop the script; it is recorded as failed.
3. Runs each extracted binary's `version` (the amd64 one under `arch -x86_64`)
   and requires exactly `culibox <tag> (<commit of the clone>)`, and each bundled
   abduco's `-v`, which must print `abduco-<version>` for the version the tag pins.
4. Asks for the results of the manual checks, one per line as
   `ID=pass|fail|na [note]`, and a blank line to finish. The checks are the
   maintainers' own list of things to try by hand on a Mac. Nothing defaults to pass.
5. Builds `macos-verification.json` and uploads it to the release, then rewrites
   the two darwin lines of the Platform status block in the release notes.

Exit codes: `0` verified; `3` the record was written but the verdict is partial or
failed (the release now says so); `1` any other failure (nothing is uploaded unless
the message says so); `2` usage. On a non-zero exit the work directory keeps its
logs and downloads, and the script prints its path.

Run it again for the same tag and the new run is added to `runs[]` in
`macos-verification.json`; the asset on the release is replaced, so earlier runs
stay in the file. If the tag now points at a different commit than an earlier run
recorded, the script stops instead of mixing runs for different files. If the
upload worked but the notes edit did not, run it again.
