package clone

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/memhome"
)

// Memory says whose host memory a clone spawn carries: Account is the account
// name ("" = the default account), AcctDir its config dir ("" = the default
// dir), Inherit whether a linked account without its own memory for the repo
// falls back to the default account's.
type Memory struct {
	Account string
	AcctDir string
	Inherit bool
}

// memRecord is the spawn record of one conversations folder: where the host
// memory came from and which notes the box already brought home.
type memRecord struct {
	Version  int                  `json:"version"`
	Account  string               `json:"account"`
	Source   string               `json:"source"`
	CloneDir string               `json:"clone_dir"`
	Slug     string               `json:"slug"`
	Notes    map[string]noteEntry `json:"notes,omitempty"`
}

// noteEntry ties a box note to the host note it was brought home as. Host ""
// means the box note was seeded as already home under its own name, or matched
// a host file byte for byte that the box did not write: it owns no host file.
type noteEntry struct {
	Host string `json:"host"`
	SHA  string `json:"sha256"`
}

const memRecordDir = "memory-home"

// maxMemRecord bounds the read of a record (it is the daemon's own file).
const maxMemRecord = 4 << 20

// HostMemoryDir is the read-only snapshot of the host memory shown to the box
// of conversations folder key.
func HostMemoryDir(stateRoot, key string) string {
	return filepath.Join(stateRoot, "boxstate", ".host-memory", key)
}

// MemorySource finds the host memory dir of repo of: under the account's dir
// when it is linked and has one, else (inherit, or the default account) under
// the default dir. exists says whether a directory is there. A linked path that
// is a symlink is resolved; one that resolves to a non-directory or to a path
// holding a comma is an error.
func MemorySource(acctDir, defaultDir string, inherit bool, of string) (dir string, exists bool, err error) {
	rel := filepath.Join("projects", memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(of)), "memory")
	def := filepath.Join(defaultDir, rel)
	if acctDir == "" {
		return resolveMemDir(def)
	}
	own := filepath.Join(acctDir, rel)
	d, ok, err := resolveMemDir(own)
	if err != nil || ok {
		return d, ok, err
	}
	if inherit {
		return resolveMemDir(def)
	}
	return own, false, nil
}

func resolveMemDir(p string) (string, bool, error) {
	r, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	st, err := os.Stat(r)
	if err != nil {
		return p, false, err
	}
	if !st.IsDir() {
		return p, false, fmt.Errorf("memory dir %s resolves to %s, which is not a directory", p, r)
	}
	if r != p && strings.Contains(r, ",") {
		return p, false, fmt.Errorf("memory dir %s resolves to %s, whose path holds a comma", p, r)
	}
	return r, true, nil
}

func memRecordName(key string) string { return path.Join(memRecordDir, key+".json") }

// readMemRecord reads the record of key; a missing one is the zero record.
func readMemRecord(dataDir, key string) (memRecord, error) {
	var r memRecord
	if !box.ValidConversationsKey(key) {
		return r, errors.New("bad conversations key")
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return r, err
	}
	defer root.Close()
	f, err := root.Open(memRecordName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMemRecord+1))
	if err != nil {
		return r, err
	}
	if len(b) > maxMemRecord {
		return memRecord{}, errors.New("memory record is too large")
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return memRecord{}, err
	}
	return r, nil
}

// writeMemRecord writes the record of key: dir 0700, file 0600, by temp file
// and rename through an os.Root on dataDir.
func writeMemRecord(dataDir, key string, r memRecord) error {
	if !box.ValidConversationsKey(key) {
		return errors.New("bad conversations key")
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(memRecordDir); errors.Is(err, fs.ErrNotExist) {
		if err := root.Mkdir(memRecordDir, 0o700); err != nil {
			return err
		}
		if err := root.Chmod(memRecordDir, 0o700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", memRecordDir)
	}
	r.Version = 1
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, tmp, err := createTemp(root, memRecordDir)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Chmod(tmp, 0o600); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, memRecordName(key)); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// createTemp makes a new 0600 file with a random name under dir, never one
// another writer made (O_EXCL), and returns it with its path.
func createTemp(root *os.Root, dir string) (*os.File, string, error) {
	for i := 0; i < 10; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, "", err
		}
		tmp := path.Join(dir, ".tmp-"+hex.EncodeToString(rnd[:])+".json")
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, tmp, err
	}
	return nil, "", errors.New("no free temp name")
}

var memRecordLocks sync.Map // key -> *sync.Mutex

// updateMemRecord reads the record of key, applies f and writes it back, all
// under a per-key mutex: two writers in this process never lose each other's
// notes. A record that cannot be read starts from the zero record.
func updateMemRecord(dataDir, key string, f func(*memRecord) error) error {
	mu, _ := memRecordLocks.LoadOrStore(dataDir+"\x00"+key, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	defer m.Unlock()
	r, err := readMemRecord(dataDir, key)
	if err != nil {
		log.Printf("clone: memory record %s: %v; starting a new one", key, err)
		r = memRecord{}
	}
	if err := f(&r); err != nil {
		return err
	}
	return writeMemRecord(dataDir, key, r)
}

// snapshotRoot makes <stateRoot>/boxstate/.host-memory/<key> (0700 dirs, no
// symlink followed) and opens it.
func snapshotRoot(stateRoot, key string) (*os.Root, error) {
	root, err := os.OpenRoot(stateRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel := ""
	for _, part := range []string{"boxstate", ".host-memory", key} {
		rel = path.Join(rel, part)
		st, err := root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(rel, 0o700); err != nil {
				return nil, err
			}
			if err := root.Chmod(rel, 0o700); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.IsDir() { // a symlink or a file where a folder belongs
			return nil, fmt.Errorf("%s is not a directory", filepath.Join(stateRoot, rel))
		}
	}
	return root.OpenRoot(rel)
}

// readRoot reads rel under root as a plain file of at most max bytes; absent or
// unreadable is nil.
func readRoot(root *os.Root, rel string, max int64) []byte {
	f, _, ok := boxread.OpenIn(root, rel)
	if !ok {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil
	}
	return b
}

// mountpointIn makes dirRel under conv as a real directory, creating missing
// parents; a symlink or a file in the way is an error.
func mountpointIn(conv *os.Root, dirRel string) error {
	cur := ""
	for _, part := range strings.Split(dirRel, "/") {
		cur = path.Join(cur, part)
		st, err := conv.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			if err := conv.Mkdir(cur, 0o755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a directory", cur)
		}
	}
	return nil
}

// prepareMemory gives the spawn its host memory: a read-only snapshot mounted
// at memory/host, the managed block in the box's own MEMORY.md and the spawn
// record. Every failure is logged and leaves the spawn without that part.
func prepareMemory(e Env, c config.Clone, mem Memory) (box.Mount, bool) {
	if e.StateRoot == "" {
		return box.Mount{}, false
	}
	dir := c.Dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	key := box.ConversationsKey(e.Instance, dir, mem.Account, c.Profile)
	// The slug of the unresolved c.Dir: Claude names the project dir after the cwd the box sees, which is c.Dir as spelled.
	slug := memhome.ClaudeProjectSlug(c.Dir)
	if e.DefaultDir == "" {
		// Memory off: a block or record left by a spawn with memory goes too.
		memoryOffKey(e.DataDir, e.StateRoot, key, slug)
		return box.Mount{}, false
	}
	memRel := slug + "/memory"
	src, exists, err := MemorySource(mem.AcctDir, e.DefaultDir, mem.Inherit, c.Of)
	if err != nil {
		log.Printf("clone: host memory for %s: %v; the box starts without it", c.Dir, err)
		exists = false
	}
	convDir, err := box.EnsureConversationsDir(e.StateRoot, key)
	if err != nil {
		log.Printf("clone: conversations folder for %s: %v; the box starts without host memory", c.Dir, err)
		return box.Mount{}, false
	}
	conv, err := os.OpenRoot(convDir)
	if err != nil {
		log.Printf("clone: conversations folder %s: %v; the box starts without host memory", convDir, err)
		return box.Mount{}, false
	}
	defer conv.Close()

	var ledger memRecord
	if e.DataDir != "" {
		if r, err := readMemRecord(e.DataDir, key); err != nil {
			log.Printf("clone: memory record of %s: %v; starting a new one", c.Dir, err)
		} else {
			ledger = r
		}
	}
	var mount box.Mount
	mounted := false
	var block []byte
	snapOK := true
	if exists {
		snap, err := snapshotRoot(e.StateRoot, key)
		if err == nil {
			defer snap.Close()
			var res memhome.SnapshotResult
			if res, err = memhome.SyncSnapshot(src, snap); err == nil {
				if len(res.Left) > 0 {
					log.Printf("clone: host memory %s: %d entries left out of the snapshot by a cap", src, len(res.Left))
				}
				block = memhome.HostBlock(readRoot(snap, "MEMORY.md", memhome.SnapshotMaxFile), excluded(conv, memRel, ledger))
			}
		}
		if err != nil {
			log.Printf("clone: host memory snapshot of %s: %v; the box starts without it", src, err)
			snapOK = false
		} else if err := mountpointIn(conv, memRel+"/host"); err != nil {
			log.Printf("clone: host memory mountpoint in %s: %v; the box starts without it", convDir, err)
			snapOK = false
		} else {
			mount = box.Mount{
				Host:     HostMemoryDir(e.StateRoot, key),
				Box:      boxProjects + "/" + slug + "/memory/host",
				Optional: true,
			}
			mounted = true
		}
	}
	if !snapOK {
		block = nil // no mount: a block would point at host/ links nobody can open
	}
	if _, err := memhome.WriteBlock(conv, memRel, block); err != nil {
		log.Printf("clone: host memory index block in %s: %v", convDir, err)
	}
	if e.DataDir != "" {
		if err := updateMemRecord(e.DataDir, key, func(rec *memRecord) error {
			rec.Account, rec.CloneDir, rec.Slug, rec.Source = mem.Account, c.Dir, slug, src
			return nil
		}); err != nil {
			log.Printf("clone: memory record of %s: %v", c.Dir, err)
		}
	}
	return mount, mounted
}

// excluded is the set of host note names the box already brought home and has
// not edited since: its box file still holds the content the record names.
func excluded(conv *os.Root, memRel string, rec memRecord) map[string]bool {
	out := map[string]bool{}
	for boxName, n := range rec.Notes {
		if !memhome.NoteNameOK(boxName) {
			continue
		}
		b := readRoot(conv, memRel+"/"+boxName, memhome.NoteMax)
		if b == nil || memhome.SHA(b) != n.SHA {
			continue
		}
		if n.Host == "" {
			continue // seeded as already home: no host note was written for it
		}
		out[n.Host] = true
	}
	return out
}
