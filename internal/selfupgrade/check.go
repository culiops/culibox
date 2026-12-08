package selfupgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// SetupLine is the release install line docs/INSTALL.md documents (its two lines
// joined into one copyable line). It is what an install that cannot upgrade itself
// is told to run.
const SetupLine = "curl -fsSLO https://github.com/culiops/culibox/releases/latest/download/setup.sh && sh setup.sh"

// ReasonNotRelease is the Report reason of a binary that is not a release build.
const ReasonNotRelease = "This CuliBox was not installed from a release."

// maxCacheBytes caps the cache file read. The file holds three short fields.
const maxCacheBytes = 64 << 10

// Report is what GET /api/upgrade shows of the daily check. It carries no error:
// a failed lookup keeps the last good answer and is only logged.
type Report struct {
	Current    string `json:"current"`
	Latest     string `json:"latest,omitempty"`
	NotesURL   string `json:"notes_url,omitempty"`
	Newer      bool   `json:"newer"`
	CheckedMs  int64  `json:"checked_ms,omitempty"`
	CanUpgrade bool   `json:"can_upgrade"`
	Reason     string `json:"reason,omitempty"`
	SetupLine  string `json:"setup_line,omitempty"`
}

// Checker asks GitHub once a day for the newest release, keeps the answer in a
// cache file and serves it to Report. Report never touches the network.
type Checker struct {
	Current   string // the running version tag
	Exe       string // the running binary, symlinks resolved
	CachePath string // <data>/upgrade-check.json
	Release   bool   // the binary is a release build; false: no lookup, no upgrade
	Lookup    func(context.Context) (Release, error)
	Now       func() time.Time // time.Now when nil
	Interval  time.Duration    // 24h in production
	Logf      func(string, ...any)

	mu      sync.Mutex
	loaded  bool
	latest  string
	notes   string
	checked int64 // Unix ms of the last good lookup; 0 when none
	probed  bool
	instOK  bool
	instWhy string
}

// cacheFile is the on-disk form of the last good answer.
type cacheFile struct {
	Latest    string `json:"latest"`
	NotesURL  string `json:"notes_url,omitempty"`
	CheckedMs int64  `json:"checked_ms"`
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) logf(format string, a ...any) {
	if c.Logf != nil {
		c.Logf(format, a...)
	}
}

// Run loads the cache, looks up when the cache is missing or older than Interval,
// then looks up again every Interval until ctx is done. A binary that is not a
// release build does nothing.
func (c *Checker) Run(ctx context.Context) {
	if !c.Release {
		return
	}
	wait := c.start(ctx)
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.lookup(ctx)
			t.Reset(c.Interval)
		}
	}
}

// start loads the cache and looks up now when it is missing, invalid or older than
// Interval. It returns how long until the next lookup is due.
func (c *Checker) start(ctx context.Context) time.Duration {
	c.mu.Lock()
	c.loadLocked()
	age := c.now().Sub(time.UnixMilli(c.checked))
	have := c.checked != 0
	c.mu.Unlock()
	c.probe()
	if have && age >= 0 && age < c.Interval {
		return c.Interval - age
	}
	c.lookup(ctx)
	return c.Interval
}

// lookup asks once. A failure is logged and keeps the last good answer; the cache
// is written only after a good one.
func (c *Checker) lookup(ctx context.Context) {
	c.probe()
	rel, err := c.Lookup(ctx)
	if err != nil {
		c.logf("upgrade check: %v", err)
		return
	}
	if !ValidTag(rel.Tag) {
		c.logf("upgrade check: the lookup returned a tag that is not vX.Y.Z")
		return
	}
	notes := rel.NotesURL
	if !validNotesURL(notes) {
		notes = ""
	}
	ms := c.now().UnixMilli()
	c.mu.Lock()
	c.loaded = true
	c.latest, c.notes, c.checked = rel.Tag, notes, ms
	c.mu.Unlock()
	if err := writeCache(c.CachePath, cacheFile{Latest: rel.Tag, NotesURL: notes, CheckedMs: ms}); err != nil {
		c.logf("upgrade check: cache not saved: %v", err)
	}
}

// probe refreshes the cached answer of Installable (once per tick and at start, so
// a request never creates a file beside the binary).
func (c *Checker) probe() {
	if !c.Release {
		return
	}
	ok, why := Installable(c.Exe)
	c.mu.Lock()
	c.probed, c.instOK, c.instWhy = true, ok, why
	c.mu.Unlock()
}

// Report is the last good answer and whether this install can upgrade itself. It
// never touches the network and is safe to call while Run is looking up.
func (c *Checker) Report() Report {
	r := Report{Current: c.Current}
	if !c.Release {
		r.Reason, r.SetupLine = ReasonNotRelease, SetupLine
		return r
	}
	c.mu.Lock()
	c.loadLocked()
	probed := c.probed
	c.mu.Unlock()
	if !probed {
		c.probe()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r.Latest, r.NotesURL, r.CheckedMs = c.latest, c.notes, c.checked
	r.Newer = Newer(c.Current, c.latest)
	r.CanUpgrade = c.instOK
	if !c.instOK {
		r.Reason, r.SetupLine = c.instWhy, SetupLine
	}
	return r
}

// loadLocked reads the cache file once. Anything wrong with it means no cache.
func (c *Checker) loadLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	cf, ok := readCache(c.CachePath)
	if !ok || cf.CheckedMs > c.now().UnixMilli() {
		return // a time in the future would hold the next lookup off
	}
	c.latest, c.notes, c.checked = cf.Latest, cf.NotesURL, cf.CheckedMs
}

// validNotesURL is the strict check Latest applies to the release page link.
func validNotesURL(u string) bool {
	return len(u) > len(releasePagePrefix) && u[:len(releasePagePrefix)] == releasePagePrefix && plainURL(u)
}

// readCache reads and validates the cache file. It never follows a symlink, never
// blocks on a FIFO and reads at most maxCacheBytes.
func readCache(path string) (cacheFile, bool) {
	var cf cacheFile
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return cf, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxCacheBytes {
		return cf, false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCacheBytes+1))
	if err != nil || len(b) > maxCacheBytes {
		return cf, false
	}
	if json.Unmarshal(b, &cf) != nil || !ValidTag(cf.Latest) || cf.CheckedMs <= 0 {
		return cacheFile{}, false
	}
	if cf.NotesURL != "" && !validNotesURL(cf.NotesURL) {
		cf.NotesURL = ""
	}
	return cf, true
}

// writeCache saves cf as 0600 through a temp file and a rename in the same
// directory, so a reader never sees half a file and a planted link is replaced,
// not written through.
func writeCache(path string, cf cacheFile) error {
	b, err := json.Marshal(cf)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".upgrade-check-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, 0o600)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
	}
	return werr
}

// Installable reports whether this user can replace the binary at exe: its
// directory must be writable, probed with a temp file the probe removes.
func Installable(exe string) (ok bool, reason string) {
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".culibox-upgrade-probe-*")
	if err != nil {
		return false, fmt.Sprintf("CuliBox is installed in %s, which this user cannot write.", dir)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true, ""
}
