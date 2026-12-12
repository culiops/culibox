package box

import (
	"strings"
	"testing"
)

// testBoxID is a full container id, as docker inspect's .Id prints it.
const testBoxID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// A mount table line per proc(5): id, parent, major:minor, root, mount point,
// options, optional fields, "-", fstype, source, super options. Root and mount
// point have space, tab, newline and backslash escaped as \ooo.
func TestParseMountTableReadsEveryField(t *testing.T) {
	table := "1 0 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro\n" +
		"36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue\n" +
		"37 1 8:1 /a\\040b/c\\011d /x\\012y\\134z ro - ext4 /dev/sda1 rw\n" +
		"38 1 0:44 / /opt rw shared:2 master:3 propagate_from:4 unbindable - tmpfs tmpfs rw\n" +
		"39 1 0:45 net:[4026531840] /run/netns/x rw - nsfs nsfs rw\n"
	got, err := parseMountTable([]byte(table))
	if err != nil {
		t.Fatal(err)
	}
	want := []mountEntry{
		{id: 1, parent: 0, dev: "8:1", root: "/", point: "/"},
		{id: 36, parent: 35, dev: "98:0", root: "/mnt1", point: "/mnt2"},
		{id: 37, parent: 1, dev: "8:1", root: "/a b/c\td", point: "/x\ny\\z"},
		{id: 38, parent: 1, dev: "0:44", root: "/", point: "/opt"},
		{id: 39, parent: 1, dev: "0:45", root: "net:[4026531840]", point: "/run/netns/x"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// The kernel prints any byte but the four escaped ones as it is, so a path that
// is not UTF-8 reads back byte for byte.
func TestParseMountTableKeepsRawBytes(t *testing.T) {
	got, err := parseMountTable([]byte("1 0 8:1 /h\xff\\134 /m\xfe rw - ext4 /dev/sda1 rw\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got[0].root != "/h\xff\\" || got[0].point != "/m\xfe" {
		t.Fatalf("entry = %q %q", got[0].root, got[0].point)
	}
}

// A table that does not read cleanly is no table: one bad line fails all of it,
// so an entry the parser skipped is never taken as a mount that is not there.
func TestParseMountTableFailsWholeOnAnyBadLine(t *testing.T) {
	good := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"
	for name, line := range map[string]string{
		"no separator":             "2 1 8:1 /a /a rw ext4 /dev/sda1 rw",
		"separator too early":      "2 1 8:1 /a - ext4 /dev/sda1 rw",
		"too few after separator":  "2 1 8:1 /a /a rw - ext4 /dev/sda1",
		"too many after separator": "2 1 8:1 /a /a rw - ext4 /dev/sda1 rw extra",
		"id not a number":          "x 1 8:1 /a /a rw - ext4 /dev/sda1 rw",
		"parent not a number":      "2 -1 8:1 /a /a rw - ext4 /dev/sda1 rw",
		"device without colon":     "2 1 81 /a /a rw - ext4 /dev/sda1 rw",
		"device not numbers":       "2 1 8:x /a /a rw - ext4 /dev/sda1 rw",
		"device with sign":         "2 1 +8:1 /a /a rw - ext4 /dev/sda1 rw",
		"mount point not absolute": "2 1 8:1 /a a rw - ext4 /dev/sda1 rw",
		"empty root":               "2 1 8:1  /a rw - ext4 /dev/sda1 rw",
		"empty options":            "2 1 8:1 /a /a  - ext4 /dev/sda1 rw",
		"empty optional field":     "2 1 8:1 /a /a rw  - ext4 /dev/sda1 rw",
		"empty fstype":             "2 1 8:1 /a /a rw -  /dev/sda1 rw",
		"empty super options":      "2 1 8:1 /a /a rw - ext4 /dev/sda1 ",
		"short escape":             "2 1 8:1 /a\\04 /a rw - ext4 /dev/sda1 rw",
		"escape at the end":        "2 1 8:1 /a /a\\ rw - ext4 /dev/sda1 rw",
		"escape not octal":         "2 1 8:1 /a\\08x /a rw - ext4 /dev/sda1 rw",
		"escape over a byte":       "2 1 8:1 /a\\400 /a rw - ext4 /dev/sda1 rw",
		"empty line":               "",
		"tab instead of space":     "2 1 8:1 /a\t/a rw - ext4 /dev/sda1 rw",
		"a line that is a word":    "garbage",
	} {
		t.Run(name, func(t *testing.T) {
			for _, table := range []string{good + line + "\n" + good, line + "\n" + good} {
				if got, err := parseMountTable([]byte(table)); err == nil {
					t.Fatalf("parsed %q as %+v, want an error", table, got)
				}
			}
		})
	}
}

func TestParseMountTableRefusesEmptyTruncatedAndOversized(t *testing.T) {
	line := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"
	if _, err := parseMountTable(nil); err == nil {
		t.Error("an empty table parsed")
	}
	if _, err := parseMountTable([]byte(strings.TrimSuffix(line, "\n"))); err == nil {
		t.Error("a table whose last line has no newline (cut short) parsed")
	}
	big := strings.Repeat(line, maxMountTable/len(line)+1)
	if len(big) <= maxMountTable {
		t.Fatal("test setup: the table is not over the cap")
	}
	if _, err := parseMountTable([]byte(big)); err == nil || !strings.Contains(err.Error(), "over") {
		t.Errorf("a table over %d bytes: err = %v, want the size refusal", maxMountTable, err)
	}
	atCap := strings.Repeat(line, maxMountTable/len(line))
	if _, err := parseMountTable([]byte(atCap)); err != nil {
		t.Errorf("a table under the cap: %v", err)
	}
}

// A parse error never quotes the table: a line holds paths, and the error ends
// up in a refusal shown in the browser and in the log.
func TestParseMountTableErrorNamesTheLineNotItsText(t *testing.T) {
	_, err := parseMountTable([]byte("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:1 /secret-name /x rw ext4\n"))
	if err == nil {
		t.Fatal("parsed")
	}
	if strings.Contains(err.Error(), "secret-name") || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want the line number and no path", err)
	}
}

// What a path shows is the last mount made on it: a later entry at the same
// mount point is on top of the earlier ones.
func TestVisibleAtIsTheLastEntryAtThatPath(t *testing.T) {
	tbl := []mountEntry{
		{id: 1, dev: "8:1", root: "/", point: "/"},
		{id: 2, parent: 1, dev: "8:1", root: "/first", point: "/w"},
		{id: 3, parent: 2, dev: "8:2", root: "/x", point: "/w/sub"},
		{id: 4, parent: 2, dev: "8:1", root: "/second", point: "/w"},
	}
	if e, ok := visibleAt(tbl, "/w"); !ok || e.root != "/second" {
		t.Fatalf("visibleAt(/w) = %+v, %v; want the last entry", e, ok)
	}
	if e, ok := visibleAt(tbl, "/w/"); !ok || e.root != "/second" {
		t.Fatalf("visibleAt(/w/) = %+v, %v; want the path cleaned", e, ok)
	}
	if _, ok := visibleAt(tbl, "/w/other"); ok {
		t.Fatal("a path with no entry of its own was found (its parent's entry is not its own)")
	}
	if _, ok := visibleAt(tbl, "/"+"w/sub/x"); ok {
		t.Fatal("a path below a mount point was found")
	}
}

// The table is the box's only when it names the box: its /etc/hostname bind is
// the one docker made from this container's own folder, by full id.
func TestBoxTableMustNameTheBox(t *testing.T) {
	hostname := func(root string) []mountEntry {
		return []mountEntry{
			{id: 1, dev: "0:50", root: "/", point: "/"},
			{id: 2, parent: 1, dev: "8:17", root: root, point: "/etc/hostname"},
		}
	}
	other := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	for _, c := range []struct {
		name string
		tbl  []mountEntry
		id   string
		ok   bool
	}{
		{"this box", hostname("/docker/containers/" + testBoxID + "/hostname"), testBoxID, true},
		{"this box, /var/lib on the root fs", hostname("/var/lib/docker/containers/" + testBoxID + "/hostname"), testBoxID, true},
		{"rootless data root", hostname("/home/u/.local/share/docker/containers/" + testBoxID + "/hostname"), testBoxID, true},
		{"another box", hostname("/docker/containers/" + other + "/hostname"), testBoxID, false},
		{"no hostname entry", []mountEntry{{id: 1, dev: "0:50", root: "/", point: "/"}}, testBoxID, false},
		{"hostname entry hidden by a later one", append(hostname("/docker/containers/"+testBoxID+"/hostname"),
			mountEntry{id: 3, parent: 2, dev: "0:51", root: "/", point: "/etc/hostname"}), testBoxID, false},
		{"id is a prefix of the named one", hostname("/docker/containers/" + testBoxID + "0/hostname"), testBoxID, false},
		{"named id ends with the id", hostname("/docker/containers/0" + testBoxID + "/hostname"), testBoxID, false},
		{"short id asked", hostname("/docker/containers/" + testBoxID + "/hostname"), testBoxID[:12], false},
		{"uppercase id asked", hostname("/docker/containers/" + strings.ToUpper(testBoxID) + "/hostname"), strings.ToUpper(testBoxID), false},
		{"empty id asked", hostname("/docker/containers//hostname"), "", false},
		{"not the hostname file", hostname("/docker/containers/" + testBoxID + "/hosts"), testBoxID, false},
		{"deleted container folder", hostname("/docker/containers/" + testBoxID + "/hostname//deleted"), testBoxID, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := tableNamesBox(c.tbl, c.id); (err == nil) != c.ok {
				t.Fatalf("tableNamesBox = %v, want ok=%v", err, c.ok)
			}
		})
	}
}

// For a mount without the record of what its bind was made on, the box's entry
// must be the bind of what the host has at the checked path now: the same
// filesystem, and the root that path has inside it, worked out from the host
// mount that holds the path.
func TestHostShowsTheEntryOfTheHostPath(t *testing.T) {
	host := []mountEntry{
		{id: 1, parent: 0, dev: "8:1", root: "/", point: "/"},
		{id: 2, parent: 1, dev: "8:2", root: "/", point: "/data"},
		{id: 3, parent: 1, dev: "8:1", root: "/srv/homes", point: "/home"},     // a bind-mounted /home
		{id: 4, parent: 1, dev: "0:35", root: "/@home", point: "/vol"},         // a btrfs-like subvolume root
		{id: 5, parent: 1, dev: "0:36", root: "/old", point: "/over"},          // under the next one
		{id: 6, parent: 5, dev: "0:37", root: "/new", point: "/over"},          // on top: the visible one
		{id: 7, parent: 1, dev: "0:38", root: "/gone//deleted", point: "/del"}, // its folder deleted
	}
	for _, c := range []struct {
		name string
		box  mountEntry
		p    string
		ok   bool
	}{
		{"on the root filesystem", mountEntry{dev: "8:1", root: "/w/proj"}, "/w/proj", true},
		{"through a bind-mounted /home", mountEntry{dev: "8:1", root: "/srv/homes/u/proj"}, "/home/u/proj", true},
		{"/home as the host shows it without the bind", mountEntry{dev: "8:1", root: "/home/u/proj"}, "/home/u/proj", false},
		{"on a subvolume", mountEntry{dev: "0:35", root: "/@home/u/proj"}, "/vol/u/proj", true},
		{"the path is the mount point", mountEntry{dev: "8:2", root: "/"}, "/data", true},
		{"the path is the subvolume's mount point", mountEntry{dev: "0:35", root: "/@home"}, "/vol", true},
		{"a longer name is not inside /data", mountEntry{dev: "8:1", root: "/database/x"}, "/database/x", true},
		{"/database taken as inside /data", mountEntry{dev: "8:2", root: "/base/x"}, "/database/x", false},
		{"under /data", mountEntry{dev: "8:2", root: "/x"}, "/data/x", true},
		{"the last of two mounts at one point", mountEntry{dev: "0:37", root: "/new/a"}, "/over/a", true},
		{"the hidden mount at that point", mountEntry{dev: "0:36", root: "/old/a"}, "/over/a", false},
		{"deleted folder", mountEntry{dev: "8:1", root: "/w/proj//deleted"}, "/w/proj", false},
		{"moved folder", mountEntry{dev: "8:1", root: "/w/proj.old"}, "/w/proj", false},
		{"another filesystem, same root", mountEntry{dev: "8:9", root: "/w/proj"}, "/w/proj", false},
		{"host mount whose folder was deleted", mountEntry{dev: "0:38", root: "/gone/deleted/a"}, "/del/a", false},
		{"host path not absolute", mountEntry{dev: "8:1", root: "/w/proj"}, "w/proj", false},
		{"host path not clean", mountEntry{dev: "8:1", root: "/w/proj"}, "/w/x/../proj", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := hostShows(host, c.box, c.p); got != c.ok {
				t.Fatalf("hostShows(%+v, %q) = %v, want %v", c.box, c.p, got, c.ok)
			}
		})
	}
	if hostShows(nil, mountEntry{dev: "8:1", root: "/w"}, "/w") {
		t.Fatal("a host table with no entry holding the path showed it")
	}
}

// A container id is docker's full one: 64 lowercase hex digits.
func TestContainerID(t *testing.T) {
	for id, ok := range map[string]bool{
		testBoxID:                  true,
		testBoxID[:12]:             false,
		strings.ToUpper(testBoxID): false,
		testBoxID + "0":            false,
		testBoxID[:63] + "g":       false,
		"":                         false,
		testBoxID[:63] + "/":       false,
		"../" + testBoxID[3:]:      false,
	} {
		if got := containerID(id); got != ok {
			t.Errorf("containerID(%q) = %v, want %v", id, got, ok)
		}
	}
}
