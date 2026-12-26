package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #474: the folders no box gets are compared by what the disk and the mount table
// say, not by their paths alone.

const rootMount = "1 0 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"

// bothTables runs f with a plain mount table (Linux) and without one (macOS).
func bothTables(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	for _, c := range []struct{ name, table string }{{"mount table", rootMount}, {"no mount table", ""}} {
		t.Run(c.name, func(t *testing.T) {
			withMountInfo(t, c.table, nil, nil)
			f(t)
		})
	}
}

// binds is a sameHostDir for bind mounts: shown is a mount point and the folder it
// shows, and a path below the one is the same path below the other.
func binds(shown map[string]string) func(a, b string) bool {
	at := func(p string) string {
		for point, of := range shown {
			if rel, ok := relUnder(p, point); ok {
				return filepath.Join(of, rel)
			}
		}
		return p
	}
	return func(a, b string) bool { return at(a) == at(b) }
}

// The home, a credential folder and a system folder under the other Unicode form
// of a name, in each way two folders can lie, with the words of the folder.
func TestHostFoldersUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	home := filepath.Join(nfc, "user")
	mkdirs(t, filepath.Join(home, ".aws", "sso"), filepath.Join(home, "proj", "sub"), filepath.Join(nfc, "work", "proj"))
	oneFolderTwoNames(t, nfc, nfd)
	const is, holds, inside = "it is, under another name, ", "it contains, under another name, ", "it is inside, under another name, "
	homeWords := "your home directory (" + home + "), which holds your credentials"
	aws := "one of your credential folders (" + filepath.Join(home, ".aws") + "), which holds keys"
	bothTables(t, func(t *testing.T) {
		for ws, want := range map[string]string{
			"user":            is + homeWords,
			"":                holds + homeWords,
			"user/.aws":       is + aws,
			"user/.aws/sso":   inside + aws,
			"user/.aws/later": inside + aws,
			"user/proj":       "",
			"user/proj/sub":   "",
			"user/later":      "",
			"work":            "",
			"work/proj":       "",
		} {
			got := protectedOverlapResolved(filepath.Join(nfd, ws), HostFolders(home))
			if want == "" && got != "" || !strings.HasPrefix(got, want) {
				t.Errorf("%q: %q, want %q", ws, got, want)
			}
		}
	})
}

func TestSystemFolderUnderAnotherName(t *testing.T) {
	etc, err := filepath.EvalSymlinks("/etc")
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(ctxTmp(t), "other")
	oneFolderTwoNames(t, etc, other)
	bothTables(t, func(t *testing.T) {
		for ws, want := range map[string]string{
			other:                         "it is, under another name, a system folder (/etc), which belongs to this machine",
			filepath.Join(other, "later"): "it is inside, under another name, a system folder (/etc), which belongs to this machine",
			filepath.Dir(other):           "",
		} {
			if got := protectedOverlapResolved(ws, HostFolders("")); got != want {
				t.Errorf("%s: %q, want %q", ws, got, want)
			}
		}
	})
}

// The same folders through a bind mount, from either side of it: the folder shown
// in the workspace, and the place it is mounted from.
func TestHostFoldersThroughBindMount(t *testing.T) {
	base := ctxTmp(t)
	home, data, ws := filepath.Join(base, "home"), filepath.Join(base, "data"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(home, ".aws", "sso"), filepath.Join(home, "proj"), filepath.Join(data, "u", "proj"), filepath.Join(ws, "in"))
	aws := filepath.Join(home, ".aws")
	etc, err := filepath.EvalSymlinks("/etc") // macOS: /private/etc
	if err != nil {
		t.Fatal(err)
	}
	const is, holds, inside = "it is, through a bind mount, ", "it contains, through a bind mount, ", "it is inside, through a bind mount, "
	for _, c := range []struct {
		name, of, at string // of is mounted at at
		ws, want     string
	}{
		{"the home", home, ws, ws, is + "your home"},
		{"the home in a folder of it", home, filepath.Join(ws, "in"), ws, holds + "your home"},
		{"a credential folder", aws, ws, ws, is + "one of your credential"},
		{"a part of one", filepath.Join(aws, "sso"), ws, ws, inside + "one of your credential"},
		{"one in a folder of it", aws, filepath.Join(ws, "in"), ws, holds + "one of your credential"},
		{"a part of one in a folder of it", filepath.Join(aws, "sso"), filepath.Join(ws, "in"), ws, holds + "one of your credential"},
		{"a system folder", etc, ws, ws, is + "a system folder (/etc)"},
		{"a system folder in a folder of it", etc, filepath.Join(ws, "in"), ws, holds + "a system folder (/etc)"},
		// The home is itself a mount: what it is mounted from is the home too.
		{"what the home is mounted from", filepath.Join(data, "u"), home, filepath.Join(data, "u"), is + "your home"},
		{"what holds that", filepath.Join(data, "u"), home, data, holds + "your home"},
		{"a project there", filepath.Join(data, "u"), home, filepath.Join(data, "u", "proj"), ""},
		{"a project in such a home", filepath.Join(data, "u"), home, filepath.Join(home, "proj"), ""},
		{"a project of the home", filepath.Join(home, "proj"), ws, ws, ""},
		{"a project of the home in a folder of it", filepath.Join(home, "proj"), filepath.Join(ws, "in"), ws, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			withMountInfo(t, rootMount+mountLine(2, 1, "8:1", c.of, c.at), nil, binds(map[string]string{c.at: c.of}))
			got := protectedOverlapResolved(c.ws, HostFolders(home))
			if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// /proc and /dev are mounts of their own, so a second one of them is found by the
// device alone.
func TestSystemMountInTheWorkspace(t *testing.T) {
	ws := filepath.Join(ctxTmp(t), "ws")
	mkdirs(t, filepath.Join(ws, "root", "dev"))
	dev := filepath.Join(ws, "root", "dev")
	withMountInfo(t, rootMount+mountLine(2, 1, "0:5", "/", "/dev")+mountLine(3, 1, "0:5", "/", dev), nil, binds(map[string]string{dev: "/dev"}))
	if got := protectedOverlapResolved(ws, HostFolders("")); !strings.HasPrefix(got, "it contains, through a bind mount, a system folder (/dev)") {
		t.Errorf("reason = %q", got)
	}
}

// One file of a system folder mounted in the workspace (/dev/null over a file no
// tool should read, /etc/hosts in a chroot) shows no more of it than a copy would. A
// single credential file is still one too many.
func TestSystemFileMountedInTheWorkspace(t *testing.T) {
	base := ctxTmp(t)
	ws, creds := filepath.Join(base, "ws"), filepath.Join(base, "creds")
	mkdirs(t, ws, creds)
	key := filepath.Join(creds, "key")
	for _, f := range []string{key, filepath.Join(ws, ".env"), filepath.Join(ws, "hosts")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ table, at, of, want string }{
		{mountLine(2, 1, "0:5", "/", "/dev") + mountLine(3, 1, "0:5", "/null", filepath.Join(ws, ".env")), ".env", "/dev/null", ""},
		{mountLine(2, 1, "8:1", "/etc/hosts", filepath.Join(ws, "hosts")), "hosts", "/etc/hosts", ""},
		{mountLine(2, 1, "8:1", key, filepath.Join(ws, ".env")), ".env", key, "it contains"},
	} {
		withMountInfo(t, rootMount+c.table, nil, binds(map[string]string{filepath.Join(ws, c.at): c.of}))
		got := protectedOverlapResolved(ws, append(HostFolders(""), ProtectedDir{Path: creds, What: "a credential folder", Inside: true}))
		if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", c.of, got, c.want)
		}
	}
}

// One folder mounted in CuliBox's own and in the workspace. The disk confirms what
// the table says, or nothing is refused: a network mount can give the same root for
// two folders. A Library folder is refused on the table alone, as before.
func TestOwnFolderSharesAMountWithTheWorkspace(t *testing.T) {
	base := ctxTmp(t)
	own, ws := filepath.Join(base, "own"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(own, "in"), filepath.Join(ws, "in"))
	table := rootMount + mountLine(2, 1, "8:1", "/third", filepath.Join(own, "in")) + mountLine(3, 1, "8:1", "/third", filepath.Join(ws, "in"))
	for _, c := range []struct {
		name string
		d    ProtectedDir
		one  bool // the disk has one folder there
		want string
	}{
		{"one folder", DataDirProtected(own), true, "it contains, through a bind mount, CuliBox's data directory"},
		{"two folders", DataDirProtected(own), false, ""},
		{"two folders, the Library", ToolsDirProtected(own), false, "it contains, through a bind mount, a " + ToolFolderKind},
		// Only a file directly in this one is CuliBox's.
		{"one folder in the config folder", ConfigDirProtected(own), true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			shown := map[string]string{}
			if c.one {
				shown[filepath.Join(own, "in")], shown[filepath.Join(ws, "in")] = "/third", "/third"
			}
			withMountInfo(t, table, nil, binds(shown))
			got := protectedOverlapResolved(ws, []ProtectedDir{c.d})
			if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// A place the disk does not confirm says nothing, and so must not end the search:
// the folder is in the workspace at another one.
func TestUnconfirmedMountHidesNoOther(t *testing.T) {
	base := ctxTmp(t)
	own, ws := filepath.Join(base, "own"), filepath.Join(base, "ws")
	mkdirs(t, own, filepath.Join(ws, "in"))
	// Two folders of one server and, in the workspace, the first of them again.
	withMountInfo(t, rootMount+mountLine(2, 1, "0:60", "/", own)+mountLine(3, 1, "0:60", "/", ws)+mountLine(4, 3, "0:60", "/", filepath.Join(ws, "in")), nil,
		binds(map[string]string{filepath.Join(ws, "in"): own}))
	if got := protectedOverlapResolved(ws, []ProtectedDir{DataDirProtected(own)}); !strings.HasPrefix(got, "it contains, through a bind mount, CuliBox's data directory") {
		t.Errorf("reason = %q", got)
	}
}

// What is mounted in a system folder from elsewhere is not the system's, so the
// same folder mounted in the workspace too is no part of a system folder. A folder
// the system has of its own is one.
func TestFolderMountedInASystemFolderAndTheWorkspace(t *testing.T) {
	base := ctxTmp(t)
	ws := filepath.Join(base, "ws")
	in := filepath.Join(ws, "app")
	mkdirs(t, in, filepath.Join(base, "app"))
	for _, c := range []struct{ of, at, want string }{
		{filepath.Join(base, "app"), "/usr/src", ""},
		{"/usr/src", "", "it contains, through a bind mount, a system folder (/usr)"},
	} {
		table, shown := rootMount+mountLine(2, 1, "8:1", c.of, in), map[string]string{in: c.of}
		if c.at != "" {
			table += mountLine(3, 1, "8:1", c.of, c.at)
			shown[c.at] = c.of
		}
		withMountInfo(t, table, nil, binds(shown))
		if got := protectedOverlapResolved(ws, HostFolders("")); c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", c.of, got, c.want)
		}
	}
}

// A file of a config folder that is mounted in the workspace, or the other way
// round, is a file the box could write.
func TestConfigFileThroughBindMount(t *testing.T) {
	base := ctxTmp(t)
	cfg, ws := filepath.Join(base, "cfg"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(cfg, "sub"), ws)
	for _, f := range []string{filepath.Join(cfg, "config.toml"), filepath.Join(ws, "config.toml"), filepath.Join(cfg, "sub", "x"), filepath.Join(ws, "x")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const holds = "it contains, through a bind mount, CuliBox's config directory"
	for _, c := range []struct{ of, at, ws, want string }{
		{filepath.Join(cfg, "config.toml"), filepath.Join(ws, "config.toml"), ws, holds},
		{filepath.Join(ws, "config.toml"), filepath.Join(cfg, "config.toml"), ws, holds},
		{filepath.Join(cfg, "sub", "x"), filepath.Join(ws, "x"), ws, ""},
		// A project in the folder itself, as when it is the home.
		{filepath.Join(cfg, "sub", "x"), filepath.Join(cfg, "config.toml"), filepath.Join(cfg, "sub"), holds},
	} {
		withMountInfo(t, rootMount+mountLine(2, 1, "8:1", c.of, c.at), nil, binds(map[string]string{c.at: c.of}))
		got := protectedOverlapResolved(c.ws, []ProtectedDir{ConfigDirProtected(cfg)})
		if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s at %s: %q, want %q", c.of, c.at, got, c.want)
		}
	}
}

// The layouts people have: none of these workspaces is refused, and no two of them
// are one. The devices of the table are not those of the disk here, as on btrfs.
func TestOrdinaryWorkspacesPass(t *testing.T) {
	base := ctxTmp(t)
	home := filepath.Join(base, "home", "user")
	in := func(p string) string { return filepath.Join(home, p) }
	a, b, disk := in("src/a"), in("src/b"), in("disk/proj")
	mkdirs(t, a, b, disk, in(".aws"), in(".ssh"), in(".claude"), in(".local/share/culibox"), in(".config/culibox"), filepath.Join(base, "data", "user", "src", "a"), filepath.Join(a, "node_modules"), filepath.Join(b, "shared"))
	for _, f := range []string{in(".bashrc"), filepath.Join(a, "bashrc")} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	own := []ProtectedDir{DataDirProtected(in(".local/share/culibox")), ConfigDirProtected(in(".config/culibox")),
		PersonalConfigDirProtected(in(".claude")), ProgramDirProtected("/usr/bin"), ToolsDirProtected(in("tools"))}
	for _, c := range []struct{ name, table string }{
		{"one disk", rootMount},
		{"no mount table", ""},
		{"another disk in the home", rootMount + mountLine(2, 1, "8:17", "/", in("disk"))},
		{"the home on its own disk", rootMount + mountLine(2, 1, "8:2", "/", filepath.Join(base, "home")) + mountLine(3, 2, "8:17", "/", in("disk"))},
		{"a bind-mounted home", rootMount + mountLine(2, 1, "8:1", filepath.Join(base, "data", "user"), home)},
		// btrfs: one device in the table, a root per subvolume.
		{"btrfs subvolumes", mountLine(1, 0, "0:30", "/@", "/") + mountLine(2, 1, "0:30", "/@home", filepath.Join(base, "home")) + mountLine(3, 2, "0:30", "/@data", in("disk"))},
		{"an overlay root", mountLine(1, 0, "0:50", "/", "/") + mountLine(2, 1, "8:1", "/var/lib/docker/volumes/w/_data", home)},
		// ostree: /usr, /etc and /var are folders of one deployment, the home is in /var.
		{"ostree", mountLine(1, 0, "0:40", "/", "/") + mountLine(2, 1, "8:3", "/ostree/deploy/os/deploy/1/etc", "/etc") + mountLine(3, 1, "8:3", "/ostree/deploy/os/deploy/1/usr", "/usr") +
			mountLine(4, 1, "8:3", "/ostree/deploy/os/var", "/var") + mountLine(5, 1, "8:3", "/ostree/deploy/os/var/home", filepath.Join(base, "home"))},
		// Single files and folders of the system kept on another disk.
		{"a system that keeps some files elsewhere", mountLine(1, 0, "0:41", "/", "/") + mountLine(2, 1, "8:4", "/", "/persist") + mountLine(3, 1, "8:4", "/etc/machine-id", "/etc/machine-id") +
			mountLine(4, 1, "8:4", "/home/user/src", in("src")) + mountLine(5, 1, "8:4", "/home/user/.ssh", in(".ssh"))},
		// Two folders of one server, each with / as its root.
		{"network mounts", rootMount + mountLine(2, 1, "0:60", "/", in("disk")) + mountLine(3, 1, "0:60", "/", in(".aws")) + mountLine(4, 1, "0:60", "/", b)},
		// CuliBox sees the files of a project mounted into its own system folders.
		{"a project's files in /etc and /usr", rootMount + mountLine(2, 1, "8:1", filepath.Join(a, "nginx.conf"), "/etc/nginx/nginx.conf") + mountLine(3, 1, "8:1", a, "/usr/src/app")},
		{"a project's file mounted in the home", rootMount + mountLine(2, 1, "8:1", filepath.Join(a, "bashrc"), in(".bashrc"))},
		{"a shared folder mounted in two projects", rootMount + mountLine(2, 1, "8:1", "/srv/shared", filepath.Join(a, "node_modules")) + mountLine(3, 1, "8:1", "/srv/shared", filepath.Join(b, "shared"))},
		{"a sibling mounted in a project", rootMount + mountLine(2, 1, "8:1", in("src/c"), filepath.Join(b, "shared"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The disk says of every pair of paths that they are two folders, but for
			// the ones the layout really has twice.
			withMountInfo(t, c.table, nil, binds(map[string]string{
				"/usr/src/app": a, "/etc/nginx/nginx.conf": filepath.Join(a, "nginx.conf"), in(".bashrc"): filepath.Join(a, "bashrc")}))
			all := []string{a, b, disk, in("src/later")}
			for i, ws := range all {
				if got := protectedOverlapResolved(ws, append(HostFolders(home), own...)); got != "" {
					t.Errorf("%s is refused: %s", ws, got)
				}
				for _, other := range all[i+1:] {
					if Overlaps(ws, other) || Overlaps(other, ws) {
						t.Errorf("%s overlaps %s", ws, other)
					}
				}
			}
		})
	}
}

// The start and the pages ask with the user's home.
func TestWorkspaceIsTheHomeUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, ".aws"), filepath.Join(nfc, "proj"))
	t.Setenv("HOME", nfd)
	m, f := newTestManagerWithFake(t)
	oneFolderTwoNames(t, nfc, nfd)
	for _, c := range []struct{ ws, want string }{
		{nfc, "it is, under another name, your home directory (" + nfd + ")"},
		{filepath.Join(nfc, ".aws"), "it is, under another name, one of your credential folders (" + filepath.Join(nfd, ".aws") + ")"},
		{filepath.Join(nfc, "proj"), ""},
	} {
		reason, bad := m.Unboxable(c.ws)
		if bad != (c.want != "") || !strings.HasPrefix(reason, c.want) {
			t.Errorf("Unboxable(%s) = %q, want %q", c.ws, reason, c.want)
		}
		_, _, _, err := m.Wrap(context.Background(), c.ws, "s-1", BoxKey{}, []string{"sh"}, nil, nil)
		if c.want == "" && err != nil || c.want != "" && (!errors.Is(err, ErrUnboxableWorkspace) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "Pick a project folder")) {
			t.Errorf("Wrap(%s) = %v, want %q and the step", c.ws, err, c.want)
		}
	}
	if f.runCount != 1 {
		t.Fatalf("%d boxes were made, want the project's", f.runCount)
	}
}

// A home, a credential folder or a folder of CuliBox on a disk that does not
// answer: the start is refused in time, and the refusal names the folder and the
// step. The folder is not taken to be apart from the workspace on a guess.
func TestHungHostFolders(t *testing.T) {
	base := ctxTmp(t)
	home, net, ws := filepath.Join(base, "home"), filepath.Join(base, "net"), filepath.Join(base, "ws")
	mkdirs(t, home, filepath.Join(net, "aws"), ws, filepath.Join(home, "proj"))
	if err := os.Symlink(filepath.Join(net, "aws"), filepath.Join(home, ".aws")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	m, _ := newTestManagerWithFake(t)
	hangDisk(t, net)
	soon(t, "the check", func() {
		for _, dir := range []string{ws, filepath.Join(home, "proj")} {
			reason, bad := m.Unboxable(dir)
			if !bad || !strings.Contains(reason, "one of your credential folders ("+filepath.Join(home, ".aws")+")") || !strings.HasSuffix(reason, tryAgainOnce) {
				t.Errorf("%s: %q", dir, reason)
			}
		}
		own := filepath.Join(net, "culibox")
		if got := protectedOverlapResolved(ws, []ProtectedDir{DataDirProtected(own)}); !strings.Contains(got, "CuliBox's data directory ("+own+")") || !strings.HasSuffix(got, tryAgainOnce) {
			t.Errorf("an own folder: %q", got)
		}
		// What the paths say needs no disk.
		if got := protectedOverlapResolved(home, HostFolders(home)); !strings.HasPrefix(got, "it is your home directory") {
			t.Errorf("the home: %q", got)
		}
		if got := protectedOverlapResolved(net, []ProtectedDir{DataDirProtected(own)}); !strings.HasPrefix(got, "it contains CuliBox's data directory") {
			t.Errorf("what holds it: %q", got)
		}
	})
}

func TestHungHome(t *testing.T) {
	base := ctxTmp(t)
	home, ws := filepath.Join(base, "net", "user"), filepath.Join(base, "ws")
	mkdirs(t, home, ws)
	t.Setenv("HOME", home)
	m, _ := newTestManagerWithFake(t)
	hangDisk(t, filepath.Join(base, "net"))
	soon(t, "the check", func() {
		if reason, bad := m.Unboxable(ws); !bad || !strings.Contains(reason, "your home directory ("+home+")") || !strings.HasSuffix(reason, tryAgainOnce) {
			t.Errorf("reason = %q", reason)
		}
	})
}

// A context path is a folder the box reads: the home and the credential folders
// are refused by the rule they have, whatever their name.
func TestContextPathUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "user", ".docker", "sub"), filepath.Join(nfc, "user", "notes"), filepath.Join(nfc, "user", "own"))
	oneFolderTwoNames(t, nfc, nfd)
	home := filepath.Join(nfd, "user")
	dirs := []ProtectedDir{DataDirProtected(filepath.Join(home, "own")), ToolsDirProtected(filepath.Join(home, "notes"))}
	bothTables(t, func(t *testing.T) {
		for p, want := range map[string]PathRefusal{
			"user":             PathHome,
			"":                 PathHoldsHome,
			"user/.docker":     PathHostSecrets,
			"user/.docker/sub": PathHostSecrets,
			"user/own":         PathProtected,
			"user/notes":       "", // a folder of the Library may be read
		} {
			_, err := CheckContextPathID(filepath.Join(nfc, p), home, dirs, nil)
			if got := ContextPathRefusal(err); got != want || (err != nil) != (want != "") {
				t.Errorf("%q: %q (%v), want %q", p, got, err, want)
			}
		}
	})
}
