// Package catalog is the set of apps that ship inside the CuliBox binary.
//
// Each app is one folder shipped/<app>/ with app.yaml at its root; the folder
// name is the app name and must equal the manifest's "app". The real catalog
// holds 1cost and the security patch app (shipped/ also keeps a .keep, which is
// not an app).
//
// The catalog loads every app once, in New. A broken app (bad manifest, a link
// or a special file anywhere in its folder, a file over the caps) is kept out
// of the list and its error is kept under its folder name: it never takes the
// other apps down. List returns the good apps together with one joined error
// naming each broken folder, so a caller may use the apps and still show the
// problem; Errors and Get give the per-app view.
package catalog

import (
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"sync"
	"testing/fstest"

	"github.com/culiops/culibox/internal/apps/manifest"
)

const (
	// MaxFileBytes is the largest single file of an app (1 MiB).
	MaxFileBytes = 1 << 20
	// MaxAppBytes is the most bytes one app may hold in total (8 MiB).
	MaxAppBytes = 8 << 20
	// MaxAppFiles bounds the number of files of one app, so a folder of
	// empty files cannot cost unbounded memory.
	MaxAppFiles = 1000
	// maxDepth bounds folder nesting inside one app.
	maxDepth = 8
)

//go:embed all:shipped
var shippedFS embed.FS

// App is one loaded, validated shipped app. The catalog is process-wide and
// shared by every caller: Manifest (and what it points to) and Files() are
// read-only. A caller that needs to change a step, a command or a file copies
// it first; editing in place would change what was validated and hashed, for
// every user.
type App struct {
	Name        string             // the folder name, equal to Manifest.App
	Version     string             // Manifest.Version
	Manifest    *manifest.Manifest // parsed and validated
	ContentHash string             // see hashFiles
	files       fstest.MapFS       // every file of the app, rooted at the app folder
}

// Files returns the app's files as an fs.FS rooted at the app folder
// (app.yaml, scripts/, prompts/...). It is a read-only in-memory snapshot, the
// same bytes the manifest was validated against and the hash was taken over.
func (a *App) Files() fs.FS { return a.files }

// Catalog holds the apps found in one fs.FS.
type Catalog struct {
	apps map[string]*App
	errs map[string]error
}

var (
	defaultOnce    sync.Once
	defaultCatalog *Catalog
)

// Default is the catalog compiled into the binary. It is loaded once, on the
// first call, and every call returns that same catalog. The catalog, its apps,
// their manifests and Files() are shared and read-only (see App).
func Default() *Catalog {
	defaultOnce.Do(func() {
		sub, err := fs.Sub(shippedFS, "shipped")
		if err != nil { // cannot happen: the embed directive names the folder
			defaultCatalog = &Catalog{apps: map[string]*App{}, errs: map[string]error{"shipped": err}}
			return
		}
		defaultCatalog = New(sub)
	})
	return defaultCatalog
}

// New loads every app folder at the top of root. A regular file at the top
// (the .keep) is not an app and is ignored.
func New(root fs.FS) *Catalog {
	c := &Catalog{apps: map[string]*App{}, errs: map[string]error{}}
	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		c.errs["."] = fmt.Errorf("catalog: %w", err)
		return c
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.Type().IsRegular():
			continue
		case !e.IsDir():
			c.errs[name] = fmt.Errorf("%s: must be a folder, not a link or special file", name)
			continue
		}
		app, err := loadApp(root, name)
		if err != nil {
			c.errs[name] = fmt.Errorf("%s: %w", name, err)
			continue
		}
		c.apps[name] = app
	}
	return c
}

// List returns the apps that loaded, sorted by name. The error is nil when
// every folder loaded, else it joins one error per broken folder; the apps are
// returned either way.
func (c *Catalog) List() ([]*App, error) {
	out := make([]*App, 0, len(c.apps))
	for _, a := range c.apps {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, c.joined()
}

// Get returns a loaded app by name. A broken app is not found; see Errors.
func (c *Catalog) Get(name string) (*App, bool) {
	a, ok := c.apps[name]
	return a, ok
}

// Errors returns the load error of each broken folder, by folder name.
func (c *Catalog) Errors() map[string]error {
	out := make(map[string]error, len(c.errs))
	for k, v := range c.errs {
		out[k] = v
	}
	return out
}

func (c *Catalog) joined() error {
	names := make([]string, 0, len(c.errs))
	for n := range c.errs {
		names = append(names, n)
	}
	sort.Strings(names)
	errs := make([]error, 0, len(names))
	for _, n := range names {
		errs = append(errs, c.errs[n])
	}
	return errors.Join(errs...)
}

func loadApp(root fs.FS, name string) (*App, error) {
	sub, err := fs.Sub(root, name)
	if err != nil {
		return nil, err
	}
	files := fstest.MapFS{}
	var total int64
	if err := collect(sub, ".", 0, files, &total); err != nil {
		return nil, err
	}
	raw, ok := files["app.yaml"]
	if !ok {
		return nil, errors.New("app.yaml is missing")
	}
	m, err := manifest.Parse(raw.Data)
	if err != nil {
		return nil, err
	}
	if m.App != name {
		return nil, fmt.Errorf("folder name must equal the app name in app.yaml (%q)", m.App)
	}
	// Validate the snapshot we keep, not the live fs: what was checked is
	// what is served and hashed.
	if err := manifest.Validate(m, files); err != nil {
		return nil, err
	}
	return &App{Name: name, Version: m.Version, Manifest: m, ContentHash: hashFiles(files), files: files}, nil
}

// collect reads every file under dir into files, refusing a link or any
// non-regular entry at any level (it looks at each directory entry's own type,
// so a link used as a parent folder is caught too) and enforcing the caps.
func collect(fsys fs.FS, dir string, depth int, files fstest.MapFS, total *int64) error {
	if depth > maxDepth {
		return fmt.Errorf("%s: folders nested deeper than %d", dir, maxDepth)
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		switch {
		case e.IsDir():
			if err := collect(fsys, p, depth+1, files, total); err != nil {
				return err
			}
		case e.Type().IsRegular():
			if len(files) >= MaxAppFiles {
				return fmt.Errorf("more than %d files", MaxAppFiles)
			}
			data, err := readCapped(fsys, p, total)
			if err != nil {
				return err
			}
			files[p] = &fstest.MapFile{Data: data, Mode: 0o444}
		default:
			return fmt.Errorf("%s: must be a regular file or folder (no link or special file)", p)
		}
	}
	return nil
}

func readCapped(fsys fs.FS, p string, total *int64) ([]byte, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%s: over the %d MiB file limit", p, MaxFileBytes>>20)
	}
	*total += int64(len(data))
	if *total > MaxAppBytes {
		return nil, fmt.Errorf("%s: the app is over the %d MiB limit", p, MaxAppBytes>>20)
	}
	return data, nil
}

// hashFiles is sha256 over the files sorted by path (byte order); for each:
// 8-byte big-endian path length, the path, 8-byte big-endian content length,
// the content. Length prefixes make the boundaries unambiguous, so no two
// different file sets hash the same input. It returns lower-case hex.
func hashFiles(files fstest.MapFS) string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	var l [8]byte
	for _, n := range names {
		binary.BigEndian.PutUint64(l[:], uint64(len(n)))
		h.Write(l[:])
		io.WriteString(h, n)
		binary.BigEndian.PutUint64(l[:], uint64(len(files[n].Data)))
		h.Write(l[:])
		h.Write(files[n].Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}
