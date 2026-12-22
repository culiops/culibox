# Reading other repos (context_paths)

`context_paths` lets a boxed agent read files outside its workspace: a partner repo's `CLAUDE.md`, a docs folder, a project registry. Each listed path is mounted **read-only at the same absolute path** inside the box, so a path written in your own notes resolves unchanged there. Boxed profiles only, in-place or clone mode. On Host the paths do not apply: a session started there runs without the mounts, with your own access to every path (see [Security](SECURITY.md)).

The box can read everything you list and has internet egress: never list secrets. For scripts and tools of your own that a box should run by name, use a [program folder](#program-folders) instead.

| Field | Meaning |
|---|---|
| `context_paths` | Up to 16 absolute, clean paths to directories or regular files. Prefer a directory to a single file (see Lifecycle). Example: `["/home/me/other-repo/docs", "/home/me/registry"]`. The profile editor shows it as "Readable host paths", one path per line, for boxed profiles only. |

The box gets the list in `AGENTBOX_CONTEXT_PATHS`, `:`-separated, so the agent (or your user-level `CLAUDE.md`) can discover what is readable. CuliBox sets it itself: a value in the profile's `env` or the daemon's environment is dropped. As with a clone's `clone_share`, a listed `CLAUDE.md` is readable but **not** loaded as project instructions, because boxed Claude runs with `--setting-sources user`; tell the agent to read it.

**Refusals** (when you save the profile and when you spawn)

- A host-tier profile, including one with no runtime set while `default_runtime` is `host`: a host session can already read any path. This is about saving the profile. A session of a boxed profile can still be started on Host from New session (or the API with `host_drops_bindings: true`); it runs without the mounts.
- More than 16 entries, a duplicate, or an entry inside another (list the outer one). A path that is not absolute or not clean, contains `:`, `,`, `"`, a control character or invalid UTF-8.
- `/`, your home directory or any directory above it, and paths that would shadow the box's own filesystem: `/etc`, `/usr`, `/var`, `/opt`, `/root`, `/run`, `/home/agent` and the other system directories, and anything inside them; and exactly `/home`, `/tmp`, `/mnt` and `/media`. A directory below those (`/tmp/x`, `/mnt/data/repo`) is fine, except CuliBox's own in-box paths `/tmp/agentbox-gh` (and anything inside it) and any `/tmp/ac-session-*`.
- A path that does not exist, has a symlink in any component, or is not a directory or regular file.
- A path equal to or inside `~/.colima`, `~/.lima`, `~/.docker` or `~/.ssh`; equal to or inside your personal Claude config directory `~/.claude` (its hooks and settings run in host sessions, so it is protected); and CuliBox's own data root, config and profile directories.
- A path inside a box-owned directory: a clone directory or one recorded in `<data dir>/clone-dirs` (see [Clone mode](CLONE-MODE.md)).
- A directory that contains a unix socket or a named pipe (FIFO) at any depth. A read-only mount does not stop the box from connecting to a socket or writing into a pipe: a Docker socket is root on the host, and a pipe feeds whatever host process reads it. The scan also refuses a directory with over 20000 entries or a subdirectory it cannot read, because either could hide one: list narrower subdirectories.
- A path that overlaps the profile's workspace (`default_cwd` or the clone directory) or `clone_of`, in either direction. Use `clone_share` to share part of a cloned repo.
- On macOS, a path that is not inside a VM folder (read-only or read-write). Add it, or its parent, in Settings › VM folders (or `culibox box share add <dir> -ro`) and apply the change; see [VM folders](MACOS.md#vm-folders). The reverse is also two steps: a folder the VM sees is in no box until a project lists it here. In Settings › VM folders, a folder like that says "In no box yet" and **Use in a project…** opens a project's readable paths with it filled in (unsaved). A path here that the VM cannot see shows **Share this folder…**.

**Warnings** (saved anyway; the save response and the profile editor show them)

- A path whose name looks like a secret or config file (`.env*`, `*.pem`, `*.key`, `config*.json`, `id_*`, `*.tfstate`, `*.tfstate.*`, `credentials*`, `*.tfvars`, `.netrc`, `.npmrc`, `.git-credentials`, `auth.json`, `*.p12`, `*.pfx`, `kubeconfig`).
- A directory with such files in it, scanned two levels deep (5000 entries, 20 names). `.gitignore` does not matter: the box reads whatever is on disk.
- A path that overlaps the workspace of another boxed in-place profile: that box can write what this one reads.

## Lifecycle

- The list is part of the box's identity. Changing it gives the profile a new box, with a fresh box home, rather than reusing the old one. Boxed sessions started in the old box cannot be resumed from the new one, and Claude's first-run onboarding may run again.
- You cannot add a path to a running box. List partner repos up front, then start a session that uses the new list.
- A listed file is mounted by inode. Git checkouts and most editors replace a file by renaming a new one over it, and a running (or reused) box keeps seeing the old one. List the folder that holds it instead where you can; a changed file inside a listed folder is seen at once. A later spawn into a box whose file (or a re-created folder) no longer matches the path starts a fresh box when the old one is idle (the old one is removed). A box that other sessions still use is kept, and the spawn is refused by the identity check below until those sessions end.
- The paths are checked when you save, again at spawn before the box is prepared, and once more right before it starts. That last check records each path's identity (device and inode), and once the box runs, and before the agent starts, CuliBox compares it with what the box actually mounted. A mismatch means the path changed in between (for example a directory swapped for a symlink); the spawn is refused and a box created for it is removed. An idle box from an earlier spawn that does not match is removed, and the same spawn starts one fresh box, checked the same way. A box that other sessions still use is kept, and the refusal asks you to end those sessions so it is recreated.
  - On Linux the identity is read on the host, without following any symlink.
  - On macOS an inode number on the Mac is not the one the box sees through the VM's file share, so the identity is read inside the box VM instead: a short script run by one `colima ssh` per boxed spawn (the workspace is read by the same script, so every boxed spawn makes it, with or without context paths), just before the box is created (for a box that is reused, just before the comparison). For each path it changes into the parent directory (`cd -P`) and refuses unless that directory's real path, as it was when the script entered it, is exactly the listed parent (a name that ends in a newline is compared with the newline), which refuses a symlink in any parent component and an unclean path. Then it looks at the last component only inside that directory, with one `lstat` that gives its type and its identity together: it must be a directory or a regular file, so a symlink, a FIFO, a socket or a device is refused, and a second `lstat` must give the same answer. The parents are never looked up a second time, so a parent flipped between a directory and a symlink while the script runs, or a last component exchanged for a FIFO or a symlink, is refused or read once, never mixed. The VM must be running, as for any boxed spawn; if the identity cannot be read, the spawn is refused.
  - A box this spawn created is compared from inside it, before the agent starts. A box that is reused may already run an agent, so nothing runs in it for the comparison: CuliBox reads the box's mount table from the host (on macOS, in the box VM, one more `colima ssh`) and checks that each mount is still the bind of the path you listed, on the same filesystem. A folder or file deleted, moved aside or replaced since shows as another one and is refused as above; a table that cannot be read refuses the spawn the same way. This compares paths, not inodes: a folder edited in place is still the same one.
- A socket or symlink that appears **after** the box starts is not caught: the mounts were made earlier and are not re-checked. Treat a listed directory as one that other tools on your machine can still change.
- Each spawn logs one line with the session id, the profile and the mounted paths.

## Known limits

- The comparison catches a path that changes after its identity was read, and nothing earlier. On Linux that read happens at the spawn's last check; on macOS it happens in the VM a little later, when the box is about to be created. A path swapped for another real directory before the read is taken as the path you listed (a symlink is refused, another real directory is not noticed). Do not list a path inside a directory another box can write.
- On macOS the VM's view of a path is what is compared. It was measured to match the box's mount on one setup (colima 0.8.1, virtiofs) and is not guaranteed on others; if it ever differed, every boxed spawn would be refused (the workspace is read the same way), not let through.
- On macOS the read is a shell script, not the descriptor-by-descriptor walk Linux uses. It relies on the kernel's own answer for the directory it entered (`pwd -P`) and one `lstat` for the last component, and was tested against a parent being flipped between a directory and a symlink, and against the last component being exchanged for a FIFO or a symlink, each in a loop, on a Linux machine with the same kind of shell and tools (dash, GNU coreutils), not in the VM itself. A path swapped between that read and docker's mount is the case the in-box comparison catches.

## Program folders

A program folder is a folder of your own scripts and tools on this machine that boxes run by name. You add it to the Library once and turn it on in each project that needs it. It differs from a readable path: its programs are on the box's `PATH`, you set it up once in the Library and not as a line in each project, and its rules are stricter (see **Refusals** below).

- **Add it** in Settings › Library, on a desktop: **Add from somewhere else…** with the folder's full path, or **Add a folder by its path…** at the end of **Add from this machine…**. A second step shows its programs before anything is kept, with those that will not work in a box, its links, and files that look like secrets. Nothing is copied: the Library keeps the path.
- **Turn it on** in the project's Library block, up to 8 folders per project; the Library holds up to 64. In `config.json` it is a `library` pick of kind `folder` ([Configuration](CONFIG.md)).
- **In the box** the folder is read-only at the same absolute path, and live: what you change on this machine reaches running sessions at once, and the box cannot change it. The agent can read every file in it.
- **By name.** A program is a file directly in the folder with the execute bit. CuliBox adds the folder at the end of the box's `PATH`, so a program named like one the box has is never used in its place. When two folders hold one name, the folder whose Library name sorts first wins. A link in the folder is not listed or counted as a program, but the box can still run it by name when what it leads to is there in the box. Not every shell finds these programs by name ([known limits](SECURITY.md#known-limits)).
- **The start note** names the programs to Claude Code: up to 8 names, then "and N more". A program the box already has is not named, and neither is one whose name has other characters than lower-case letters, digits, `.`, `_` and `-`.
- **Who gets them.** Every boxed session of the project, a shell too, except an app's Open session, which loads no program folders. The companion shell beside a session runs with the quick-shell settings, so it does not get them. On Host they do not apply.

**Refusals** (when you add the folder, and again when a session starts, except where noted)

- A path that is not full and clean, is a file, or has a link in any part of it.
- Your home folder or a folder above it, a system folder or one boxes use for themselves, `~/.ssh` and the other folders a readable path may not name, your `~/.claude`, and CuliBox's own folders.
- A folder a box can write: it is, is inside or holds a folder a box works in or has worked in, the default folder of any box project (also one no box has worked in yet), a private copy of a repository, or CuliBox's data folder. A link directly in it that leads to such a place, or that CuliBox cannot follow, refuses it too.
- A socket or a named pipe at any depth, more than 20,000 entries in all, more than 1,000 directly in it, or a folder (this one or one inside it) that CuliBox cannot open. A file that CuliBox cannot read is accepted.
- A file in it that has another name on this computer (a hard link), another disk or folder mounted inside it, or a folder that every user of this computer can write (the folder, a folder above it that lacks the sticky bit `/tmp` has, or something directly in it).
- Checked only when you add it: a folder that is, is inside or holds one already in the Library.

A project cannot turn on a folder that it also reads through `context_paths`, or that it works in. At a session start, a folder that no longer passes is left out: the session starts without it, and New session and the session's Access tab say why. A folder that stops passing these checks while the session is starting refuses the start.

While a folder is in the Library, turned on or not, no box can work in it, inside it or around it: remove it from the Library first. Removing it turns it off in the projects that use it and leaves your files alone. A project defined in `config.json` must be edited there first; until then the removal is refused. Docs that come home and the automatic merge never put a box's file into it (see [Security](SECURITY.md#known-limits)).

**Lifecycle.** It is that of the readable list above: another set of folders gives the next session a new box, and running sessions keep theirs. A change to the files inside needs nothing. When the folder itself is replaced, an idle box is made anew; while sessions use the box, the next start is refused until they end.

