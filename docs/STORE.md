# Store

CuliBox can hold secret values itself: tokens, a GitHub App private key, the Claude OAuth token. Anywhere config takes a value reference (`file` or `env`) it can also say `{"type": "store", "id": "<id>"}`, and the older `secret_sources` list accepts `{"type": "store"}`. On disk there is only ciphertext (age), so the store directory is safe to back up.

## What it protects against, and what it does not

- **It protects against a disk snapshot or backup** taken by your hosting provider or a backup job: the values in the store are unreadable without the passphrase (Linux) or the login Keychain item (macOS).
- **It does not hide values from agents.** While the store is unlocked, any process running as your user, a host-tier agent included, can read the master key and so every value. Boxed agents cannot. A value still reaches the box the way it always did (env for a declared secret, `agentbox-env` for a static token, the git helper for GitHub). And `culibox env` gives the tokens of a project saved as Host to any program that runs as you, while CuliBox runs (see [Security](SECURITY.md#host-credentials)).
- **It only protects what you move into it.** A value that is also in an env file, a shell profile or your home directory is still readable from a snapshot. The same goes for everything else on the machine that CuliBox does not own, such as SSH keys and cloud-CLI caches.
- It is not a vault product: one machine, one user, no sync.

**From the web UI.** **Settings → Credentials** is the usual way in. Its encrypted-store strip creates the store (**Create the encrypted store**) and, on Linux, locks it (**Lock now**). The forms that take a secret store it for you: **Add service token** and the GitHub App form put the pasted value or key in the store. **Stored values → Set a value** (a fold on a desktop) adds any other value by id. Values are write-only: you can replace or delete one, never read it back. The CLI below does the same without the browser.

**Commands.** The CLI honours `-config` like the rest of CuliBox, writes the files directly and does not need the daemon running.

| Command | What it does |
|---|---|
| `culibox store init` | Create the store. Linux asks for a passphrase (at least 12 characters; twice on a terminal, one line when piped) and leaves the store unlocked. macOS keeps the master key in the login Keychain. |
| `culibox store status` | Initialized or not, locked or unlocked, time left, number of values. |
| `culibox store unlock` | Linux: ask for the passphrase and unlock for `store.unlock_ttl`. |
| `culibox store lock` | Linux: lock now. |
| `culibox store passwd` | Linux: change the passphrase. Values are not re-encrypted. |
| `culibox store set <id>` | Read a value from stdin and store it. The value is never an argument. On a terminal it is read without echo; when piped, all of stdin is read and one trailing newline is trimmed. Works while locked. |
| `culibox store rm <id>` | Delete a value. |
| `culibox store list` | Ids, last-updated time and what refers to each id. There is no `get`, and values are never printed. |

An id is 1 to 64 characters of letters, digits, `_` and `-`, starting with a letter or digit, and a value is at most 64 KiB.

**Unlock and TTL.** On Linux the master key sits in the kernel user keyring, not in the daemon, so unlocking survives a daemon restart. It does not survive a reboot. Unlock with `culibox store unlock`, or from the web UI: when the store is locked, **Unlock** on the sidebar's "Store locked" row opens the passphrase field (on a phone, a banner has it), and Settings › Credentials has the same field and a Lock button. Web unlock needs the browser session (an API bearer token cannot unlock) and failed attempts are rate limited. The key expires after `store.unlock_ttl` (default 7 days, a new unlock resets it, reads do not extend it); a lock or an expiry takes effect on the next value lookup. If you reach CuliBox through a tunnel or proxy that terminates TLS, the passphrase is visible to that proxy in transit when you type it into the web UI. `culibox store unlock` on the machine does not have that exposure. A forgotten passphrase cannot be recovered: remove `<data_dir>/store` and set the values again.

**After a reboot the store is locked.** Anything that needs a store value is then refused until someone unlocks: a spawn fails with `store is locked`, a running boxed session's next token fetch gets a 503, and [`culibox env`](STATIC-TOKENS.md#in-a-script-without-a-session) fails with `the store is locked; unlock it in CuliBox or run: culibox store unlock`. If the Claude token is in the store, that means every boxed Claude session that uses it, and every Host session on a named account that keeps its token there. A Host session on `default` [still starts](FEATURES.md#contain). Sessions that stopped with the reboot come back as stopped rows: unlock first, then use **Reopen all**. While the store is locked, Reopen all is refused, so you unlock once instead of seeing one failure per session.

**The Claude token.** The usual way is **Settings → Agent accounts**, which takes a pasted token for a Claude account. The `default` account's is stored as `ACCT_DEFAULT_TOKEN` (after [combining `claude-box`](UPGRADING.md#one-account-default-holds-the-box-token) it can be `ACCT_CLAUDE_BOX_TOKEN`), a named account's as `ACCT_<NAME>_TOKEN`. CuliBox does not save the `default` token when something else already reads its store id. (`culibox init` offers this for the `default` account. It can skip the token, and then no store is made.)

**Moving a Claude token you keep in the daemon's environment.** If the token still comes from `CLAUDE_CODE_OAUTH_TOKEN` in the daemon's environment, you can move it into the store:

1. In **Settings → Agent accounts**, on a computer, press **Set up a token for boxes** on the `default` row and paste the token (`printenv CLAUDE_CODE_OAUTH_TOKEN` shows it). The token goes into the store as `ACCT_DEFAULT_TOKEN`. For another account's token, create an agent account and paste it there.
2. Boxes on `default` use it with nothing to choose; Host sessions use your own login, and this token only when that login has ended, or when Claude refused it and you chose **Use the saved token**. For a named account, choose it on your profiles. (A config that still uses the older `secret_sources` list can instead run `printenv CLAUDE_CODE_OAUTH_TOKEN | culibox store set CLAUDE_CODE_OAUTH_TOKEN` and add `{"type": "store"}` before the `env` source; see [Older forms that still load](CONFIG.md#older-forms-that-still-load).)
3. Delete the value from every env file and shell profile that still holds it (the file your service manager loads as `EnvironmentFile=`, your dev and prod copies, your login shell's profile).
4. Restart CuliBox and check for leftovers. At start the daemon logs one line for each name the store serves that is still in the daemon's own environment, and Settings shows the same list for the running daemon. `culibox doctor` only checks the environment it is run from, so it does not see what your service manager gives the daemon.

The protection exists only once every plaintext copy is gone.

**On macOS** there is no lock cycle: the Keychain holds the master key, `status` shows `expires: never`, and `unlock`, `lock` and `passwd` do nothing.

### Docker's seccomp profile

**Docker's seccomp profile must stay on.** The box barrier for the master key is Docker's default seccomp profile, which refuses the `keyctl` calls a box would need to read it. On Linux, at each boxed spawn CuliBox checks that seccomp is active, and when it is not (and a store exists) it refuses the spawn, and `culibox doctor` fails. A box that was already running when you ran `culibox store init` is not re-checked: a container keeps the seccomp profile it was created with, so a box created while seccomp was off can read the keyring once the store is unlocked. If your host runs Docker with seccomp off, stop those boxes before `store init`. macOS boxes run in a VM and the store key stays in the host Keychain, so this gate does not apply there.

**To turn it back on.** Docker applies its default seccomp profile unless the daemon was started with `--seccomp-profile=unconfined`, or `/etc/docker/daemon.json` has `"seccomp-profile": "unconfined"`. Remove that setting, then restart Docker (`sudo systemctl restart docker`). To check, run `docker info --format '{{.SecurityOptions}}'`: with the profile on it lists `name=seccomp,profile=builtin` (older Docker says `profile=default`). CuliBox reads the same line. It counts seccomp as on only when `name=seccomp` is listed and `profile=unconfined` is not, and it refuses the spawn when Docker cannot be asked. A refused start shows **How to turn it back on**, which opens this section; the change is in Docker's settings, so CuliBox does not make it for you. Boxes that are already running keep the profile they were created with (see above), so end them and start new ones.

**On Docker Desktop** (Linux or WSL) the profile also reads as off, but turning it on does not help: CuliBox's boxes do not run there. Use Docker Engine instead, see [Docker Desktop and WSL](INSTALL.md#docker-desktop-and-wsl).
