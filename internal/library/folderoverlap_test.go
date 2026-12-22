package library

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// folderBase is a new folder, no link in its path, that a program folder may
// sit below. A temp dir under a place the shape rule refuses (/home/agent in a
// box) is replaced by one in /tmp.
func folderBase(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if config.CheckToolFolderShape(d) == nil {
		return d
	}
	if d, err = os.MkdirTemp("/tmp", "cbtools"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if d, err = filepath.EvalSymlinks(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func folderMkdir(t *testing.T, elem ...string) string {
	t.Helper()
	p := filepath.Join(elem...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFolderOverlapBothWays(t *testing.T) {
	base := folderBase(t)
	ws := WritablePlace{folderMkdir(t, base, "work", "ws"), "workspace"}
	folderMkdir(t, ws.Path, "bin")
	copies := WritablePlace{folderMkdir(t, base, "clones", "repo"), "copy"}
	folderMkdir(t, copies.Path, "bin")
	data := WritablePlace{folderMkdir(t, base, "share", "culibox"), "data"}
	folderMkdir(t, data.Path, "bin")
	state := WritablePlace{folderMkdir(t, base, "state", "culibox"), "data"}
	unmade := WritablePlace{filepath.Join(base, "later", "ws"), "workspace"}
	folderMkdir(t, base, "later")
	folderMkdir(t, base, "work", "ws2")
	if err := os.Symlink(ws.Path, filepath.Join(base, "to-ws")); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(base, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	all := []WritablePlace{ws, copies, data, state, unmade}

	type row struct {
		name   string
		folder string
		places []WritablePlace
		fold   bool
		want   WritablePlace
		how    string
	}
	rows := []row{
		{"inside a workspace", ws.Path + "/bin", all, false, ws, "is inside"},
		{"holds a workspace", base + "/work", all, false, ws, "holds"},
		{"is a workspace", ws.Path, all, false, ws, "is"},
		{"inside a copy", copies.Path + "/bin", all, false, copies, "is inside"},
		{"holds a copy", base + "/clones", all, false, copies, "holds"},
		{"inside the data folder", data.Path + "/bin", all, false, data, "is inside"},
		{"holds the state root", base + "/state", all, false, state, "holds"},
		{"holds a workspace not made yet", base + "/later", all, false, unmade, "holds"},
		{"a link to a workspace", base + "/to-ws", all, false, ws, "is"},
		{"below a link to a workspace", base + "/to-ws/bin", all, false, ws, "is inside"},
		{"a workspace spelled by a link", ws.Path + "/bin", []WritablePlace{{base + "/to-ws", "workspace"}}, false,
			WritablePlace{base + "/to-ws", "workspace"}, "is inside"},
		{"a sibling", base + "/work/ws2", all, false, WritablePlace{}, ""},
		{"a sibling, case ignored", base + "/work/WS2", all, true, WritablePlace{}, ""},
		{"no places", ws.Path, nil, false, WritablePlace{}, ""},
		{"another case, inside", base + "/WORK/Ws/bin", all, true, ws, "is inside"},
		{"another case, holds", base + "/WORK", all, true, ws, "holds"},
		{"another case, equal", base + "/work/WS", all, true, ws, "is"},
		// Fail closed: what cannot be resolved may be the same folder.
		{"a folder that cannot be resolved", loop + "/bin", all, false, ws, "is"},
		{"a place that cannot be resolved", base + "/work/ws2", []WritablePlace{{loop + "/ws", "workspace"}}, false,
			WritablePlace{loop + "/ws", "workspace"}, "is"},
		{"a relative folder", "work/ws2", all, false, ws, "is"},
		{"a relative place", base + "/work/ws2", []WritablePlace{{"ws", "workspace"}}, false, WritablePlace{"ws", "workspace"}, "is"},
		{"a place without a path", base + "/work/ws2", []WritablePlace{{"", "data"}}, false, WritablePlace{"", "data"}, "is"},
	}
	if runtime.GOOS != "darwin" {
		// On macOS the file system itself says these are one folder.
		rows = append(rows, row{"another case counts as another folder", base + "/work/WS", all, false, WritablePlace{}, ""})
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got, how := findOverlap(r.folder, r.places, r.fold)
			if got != r.want || how != r.how {
				t.Fatalf("findOverlap(%q) = %+v, %q; want %+v, %q", r.folder, got, how, r.want, r.how)
			}
			if r.fold {
				return
			}
			if got, ok := OverlapsWritable(r.folder, r.places); ok != (r.how != "") || got != r.want {
				t.Fatalf("OverlapsWritable(%q) = %+v, %v; want %+v", r.folder, got, ok, r.want)
			}
		})
	}
}
