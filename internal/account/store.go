package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
)

const (
	accountsDir = "accounts" // <dataDir>/accounts
	binDir      = "bin"      // <dataDir>/bin (embedded statusLine script)
)

// Store persists non-default accounts in accounts.json and derives their dirs.
// Every write under dataDir goes through one os.Root so a planted symlink
// cannot redirect it outside.
type Store struct {
	mu           sync.Mutex
	root         *os.Root // dataDir
	dataDir      string
	jsonRel      string // accounts.json, relative to root
	accountsRoot string // <dataDir>/accounts (absolute, for reporting paths)
	defaultDir   string // the default account's config dir
	// defaultInherit is the default account's tick (DefaultAccountFile).
	defaultInherit bool
	// personal is PersonalFile, never nil after Open, replaced whole under mu and
	// read without it (personalNow); personalBad: what is there cannot be read,
	// and the next write keeps it aside.
	personal    atomic.Pointer[Personal]
	personalBad bool
	byName      map[string]Account
	// merge, set by serve only, lets the Store merge split project memory
	// (memmerge.go). nil: never merged.
	merge *MergeHooks
	// memMu is held while a memory folder is merged and while notes are written
	// into one (WithMemory). Taken after mu; nobody takes mu with it held.
	memMu sync.Mutex
	// chatMove, one slot, is held for each chat MoveHostChats moves
	// (combine_claude.go), so two calls take turns. Never with mu: a spawn
	// asks the Store while a move waits.
	chatMove chan struct{}
}

// Open loads accounts.json (path must live inside dataDir). A missing file is
// an empty store.
func Open(path, dataDir, defaultDir string) (*Store, error) {
	rel, err := filepath.Rel(dataDir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("account: %s is not inside data dir %s", path, dataDir)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	s := &Store{
		root:         root,
		dataDir:      dataDir,
		jsonRel:      rel,
		accountsRoot: filepath.Join(dataDir, accountsDir),
		defaultDir:   defaultDir,
		byName:       map[string]Account{},
		chatMove:     make(chan struct{}, 1),
	}
	s.defaultInherit = readDefaultInherit(root)
	p, bad := readPersonal(root)
	s.personal.Store(&p)
	s.personalBad = bad
	b, err := root.ReadFile(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	var list []Account
	if err := json.Unmarshal(b, &list); err != nil {
		root.Close()
		return nil, fmt.Errorf("account: parse %s: %w", path, err)
	}
	for _, a := range list {
		if err := a.Validate(); err != nil {
			root.Close()
			return nil, fmt.Errorf("account: %s: %w", path, err)
		}
		s.byName[a.Name] = a
	}
	s.reprovisionAll()
	return s, nil
}

// reprovisionAll brings every registered account up to this build's script and
// delegate. provision otherwise runs only on Create/Update, so without this an
// upgraded daemon would leave existing accounts on the old statusLine script.
// provision is idempotent and never clobbers; one account failing is logged
// and must not stop the daemon (or the other accounts).
func (s *Store) reprovisionAll() {
	names := make([]string, 0, len(s.byName))
	for n := range s.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := s.provision(s.resolvedLocked(s.byName[n])); err != nil {
			log.Printf("account %q: re-provision on startup failed (continuing): %v", n, err)
		}
	}
}

// Close releases the dataDir root.
func (s *Store) Close() error { return s.root.Close() }

// Root is the account's own directory; ConfigDir is its claude/ child. The
// nesting keeps .claude.json per-account whether Claude Code writes it inside
// CLAUDE_CONFIG_DIR or beside it.
func (s *Store) Root(name string) string { return filepath.Join(s.accountsRoot, name) }

// LoginDir is the account's own login folder, <Root>/login: where a host login
// session for this account runs, so the credentials it writes stay with the
// account. It is made ready here: created 0700 through the data root if missing,
// refused when it is anything but a plain directory (a symlink or a file is
// never followed), and narrowed to 0700 when wider. It is never emptied. The
// default account has none: its login lives in the user's own config dir.
func (s *Store) LoginDir(name string) (string, error) {
	if name == "" || name == Default {
		return "", errors.New("the default account has no login folder")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byName[name]; !ok {
		return "", fmt.Errorf("%w %q", ErrUnknown, name)
	}
	acctRel := filepath.Join(accountsDir, name)
	if fi, err := s.root.Lstat(acctRel); err == nil && !fi.IsDir() {
		return "", fmt.Errorf("account %q: %s is not a plain folder", name, s.Root(name))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	rel := filepath.Join(acctRel, "login")
	if err := s.root.MkdirAll(rel, 0o700); err != nil {
		return "", err
	}
	fi, err := s.root.Lstat(rel)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("account %q: %s is not a plain folder", name, filepath.Join(s.Root(name), "login"))
	}
	if fi.Mode().Perm() != 0o700 {
		if err := s.root.Chmod(rel, 0o700); err != nil {
			return "", err
		}
	}
	return filepath.Join(s.Root(name), "login"), nil
}

func (s *Store) resolvedLocked(a Account) Resolved {
	return Resolved{Account: a, ConfigDir: filepath.Join(s.Root(a.Name), "claude")}
}

// defaultLocked is the default account with its stored tick and token.
func (s *Store) defaultLocked() Resolved {
	r := DefaultResolved(s.defaultDir)
	r.InheritPersonal = s.defaultInherit
	p := s.personalNow()
	r.TokenSecret, r.LoginAside = p.TokenSecret, p.LoginAside
	return r
}

func (s *Store) List() []Resolved {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Resolved{s.defaultLocked()}
	names := make([]string, 0, len(s.byName))
	for n := range s.byName {
		if s.personalNow().Canonical(n) == n { // a combined claude-box is default
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, s.resolvedLocked(s.byName[n]))
	}
	return out
}

func (s *Store) Resolve(name string) (Resolved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if name = s.personalNow().Canonical(name); name == Default {
		return s.defaultLocked(), nil
	}
	a, ok := s.byName[name]
	if !ok {
		return Resolved{}, fmt.Errorf("%w %q", ErrUnknown, name)
	}
	return s.resolvedLocked(a), nil
}

func (s *Store) Create(a Account) (Resolved, error) {
	r, err := s.create(a)
	if err == nil && a.InheritPersonal {
		s.mergeInherited(a.Name) // a folder left by a deleted account of that name
	}
	return r, err
}

func (s *Store) create(a Account) (Resolved, error) {
	if err := a.Validate(); err != nil {
		return Resolved{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byName[a.Name]; ok || s.personalNow().Canonical(a.Name) != a.Name {
		return Resolved{}, fmt.Errorf("%w: %q", ErrExists, a.Name)
	}
	r := s.resolvedLocked(a)
	if err := s.provision(r); err != nil {
		return Resolved{}, err
	}
	s.byName[a.Name] = a
	if err := s.flushLocked(); err != nil {
		delete(s.byName, a.Name)
		return Resolved{}, err
	}
	return r, nil
}

// Update changes an account's token and inherit tick. With inherit on and the
// merge hooks set (serve), its split project memory is merged after the
// account is saved, outside the Store's lock.
func (s *Store) Update(name, tokenSecret string, inherit bool) (Resolved, error) {
	r, err := s.update(name, tokenSecret, inherit)
	if err == nil && inherit {
		s.mergeInherited(name)
	}
	return r, err
}

func (s *Store) update(name, tokenSecret string, inherit bool) (Resolved, error) {
	if name == "" || name == Default {
		return Resolved{}, errors.New("the default account cannot be edited")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byName[name]
	if !ok || s.personalNow().Canonical(name) != name {
		return Resolved{}, fmt.Errorf("%w %q", ErrUnknown, name)
	}
	prev := a
	a.TokenSecret, a.InheritPersonal = tokenSecret, inherit
	if err := a.Validate(); err != nil {
		return Resolved{}, err
	}
	r := s.resolvedLocked(a)
	if err := s.provision(r); err != nil {
		return Resolved{}, err
	}
	s.byName[name] = a
	if err := s.flushLocked(); err != nil {
		s.byName[name] = prev
		return Resolved{}, err
	}
	return r, nil
}

// Delete unregisters an account. Its directory is left on disk: it holds the
// login and transcripts analytics still reads. The caller reports root.
func (s *Store) Delete(name string) (string, error) {
	if name == "" || name == Default {
		return "", errors.New("the default account cannot be deleted")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.byName[name]
	if !ok || s.personalNow().Canonical(name) != name {
		return "", fmt.Errorf("%w %q", ErrUnknown, name)
	}
	delete(s.byName, name)
	if err := s.flushLocked(); err != nil {
		s.byName[name] = a
		return "", err
	}
	return s.Root(name), nil
}

// flushLocked writes accounts.json atomically (tmp + fsync + rename), all
// through the dataDir root.
func (s *Store) flushLocked() error {
	list := make([]Account, 0, len(s.byName))
	for _, a := range s.byName {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.root, s.jsonRel, b, 0o600)
}

// writeFileAtomic replaces name (relative to root) with b: write a sibling tmp
// file, fsync it, rename over the target, then fsync the directory.
func writeFileAtomic(root *os.Root, name string, b []byte, perm os.FileMode) error {
	tmp := name + ".tmp"
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil { // durable before the rename
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil { // atomic replace
		return err
	}
	if d, err := root.Open(filepath.Dir(name)); err == nil { // make the rename durable
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
