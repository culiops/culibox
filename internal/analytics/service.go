package analytics

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrIngestBusy is returned by Ingest when a pass is already running, or none
// may run yet (HoldUntil). Ingestion MUST be serialized: the read offset is loaded outside the write transaction, so
// two overlapping passes would both start from the same offset and additively
// upsert the same bytes twice — silent, irreversible double-counting.
var ErrIngestBusy = errors.New("analytics: ingest already running")

// Service ties the store, the transcript roots, and the ingest schedule together.
// It is the only type the web/main layers touch.
type Service struct {
	store    *Store
	roots    []string
	interval time.Duration
	boxState string // <dataDir>/boxstate; roots inside it are walked through os.Root
	home     string // the user's home; its .claude/projects is the host root
	seeded   bool   // SeedLegacyDims has run in this process
	// pass has one slot, held for the duration of one Ingest pass or one Paused.
	// A channel, so Paused can wait with a context and is next in line: passes
	// run back to back cannot starve it.
	pass chan struct{}
	hold <-chan struct{} // HoldUntil; nil: no hold

	carryOnly bool // OpenCarrier: no usage is counted

	// resolveEnv reads the live profiles and clone dirs; nil resolves from a zero env.
	resolveEnv func() ResolveEnv

	// costs is the all-days cost per conversation id, rebuilt after every
	// ingest pass (see refreshCosts) so a session list reads a map, not SQL.
	// costMu guards only the map pointer; it is never held across a query and
	// never while taking another lock.
	costMu sync.RWMutex
	costs  map[string]float64
}

// New opens the analytics DB at dbPath and returns a Service over the given
// transcript root glob patterns (e.g. ~/.claude/projects and
// <dataDir>/boxstate/*/.claude/projects), re-expanded on every Ingest.
func New(dbPath string, roots []string, interval time.Duration) (*Service, error) {
	st, err := Open(dbPath)
	if err != nil {
		return nil, err
	}
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	svc := &Service{store: st, roots: roots, interval: interval, pass: make(chan struct{}, 1)}
	// Seed the map from what is already stored, so a restart does not show
	// $0.00 for a whole interval while the first ingest is still scanning.
	svc.refreshCosts()
	return svc, nil
}

// OpenCarrier opens the analytics DB as New does, for Paused and CarryOffsets
// alone while usage data is off: they carry read offsets and count nothing. No
// pass may run on it. Close it after the moves.
func OpenCarrier(dbPath string, roots []string) (*Service, error) {
	st, err := Open(dbPath)
	if err != nil {
		return nil, err
	}
	return &Service{store: st, roots: roots, pass: make(chan struct{}, 1), carryOnly: true}, nil
}

// Check reports why the analytics DB at dbPath cannot be opened, nil when it can.
// It changes nothing in it. Next to one that was closed cleanly it leaves an
// empty -wal and a -shm file, as any read-only open of a WAL database does; the
// next open takes them over. immutable=1 would leave none, but it does not look
// at a serve that is writing.
func Check(dbPath string) error {
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	var n int
	return db.QueryRow(`SELECT COUNT(*) FROM sqlite_master`).Scan(&n)
}

// refreshCosts rebuilds the cost map from the store. On a query error it keeps
// the previous map: a stale price beats wiping every session to $0.00.
func (s *Service) refreshCosts() {
	m, err := s.store.ConversationCosts()
	if err != nil {
		log.Printf("analytics: cost map refresh failed, keeping the previous one: %v", err)
		return
	}
	s.costMu.Lock()
	s.costs = m
	s.costMu.Unlock()
}

// CostOf sums the cached cost of the given conversation ids (an id with no
// rows counts 0). It reads the map built by the last ingest pass; it never
// touches SQLite, so it is cheap enough for every session-list poll.
func (s *Service) CostOf(sids []string) float64 {
	s.costMu.RLock()
	defer s.costMu.RUnlock()
	var sum float64
	for _, id := range sids {
		sum += s.costs[id]
	}
	return sum
}

// SetBoxState names the directory whose subtrees a contained agent writes
// (<dataDir>/boxstate). Any root that resolves inside it is walked through an
// os.Root that refuses symlinks (see ingestBoxRoot); all other roots keep the
// plain walk. Call it before Start.
func (s *Service) SetBoxState(dir string) { s.boxState = filepath.Clean(dir) }

// SetHome names the user's home directory, so a transcript under
// <home>/.claude/projects is known to be host usage. Call it before Start.
func (s *Service) SetHome(home string) { s.home = filepath.Clean(home) }

// SetResolveEnv names the source of the live config that files a session under
// its workspace. It is called on every pass that has a session to resolve, so a
// profile saved after boot counts. Without it a zero env is used. Call it before
// Start.
func (s *Service) SetResolveEnv(f func() ResolveEnv) { s.resolveEnv = f }

// resolvePending files every session that has no workspace yet, or that none
// explained, from the config as it is now. A resolved session is not filed
// again, except one filed by its folder name (legacy) before its transcript
// gave it a cwd: that one is filed once more, from the cwd. It runs inside the
// pass, after the walk
// has added this pass's sessions. A failure is logged and does not fail the pass:
// the rows stay pending and the next pass retries them.
func (s *Service) resolvePending() {
	rows, err := s.store.PendingDims()
	if err != nil {
		log.Printf("analytics: listing sessions to file: %v", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	known, err := s.store.KnownPaths()
	if err != nil {
		log.Printf("analytics: listing known folders: %v", err)
		return
	}
	var env ResolveEnv
	if s.resolveEnv != nil {
		env = s.resolveEnv()
	}
	z := NewResolver(env, known) // rule 5's candidates, slugged once for the whole pass
	failed := 0
	for _, r := range rows {
		if err := s.store.SetResolved(r.SessionID, r.Project, z.Resolve(r.DimIn)); err != nil {
			if failed == 0 {
				log.Printf("analytics: filing session %q: %v", r.SessionID, err)
			}
			failed++
		}
	}
	if failed > 1 {
		log.Printf("analytics: %d more sessions could not be filed", failed-1)
	}
}

// classify says where a transcript path ran, from the root it sits under. The
// data dir is the parent of the box-state dir. Pure string work, no stat.
func (s *Service) classify(path string) (RootInfo, string, bool) {
	home, dataDir := s.home, ""
	if home == "." {
		home = ""
	}
	if s.boxState != "" && s.boxState != "." {
		dataDir = filepath.Dir(s.boxState)
	}
	return classifyPath(path, home, dataDir)
}

// inBoxState reports whether root lies strictly inside the box-controlled dir.
func (s *Service) inBoxState(root string) bool {
	if s.boxState == "" || s.boxState == "." {
		return false
	}
	rel, err := filepath.Rel(s.boxState, filepath.Clean(root))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// followOwn reports whether root is the person's own ~/.claude/projects and a
// link that may be read through: people keep that folder on another disk or in
// a dotfiles repo. No other root is followed when it is a link, least of all
// one an account or a box writes, which could point the pass anywhere. Nor is
// the own link when it leads into, or around, what another root reads (its
// transcripts would count twice) or the boxes' folders.
func (s *Service) followOwn(root string, roots []string) bool {
	if s.home == "" || s.home == "." || filepath.Clean(root) != filepath.Join(s.home, ".claude", "projects") || !isLink(root) {
		return false
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	others := []string{s.boxState}
	for _, r := range roots {
		// A box's path is not resolved (it chose the links in it), and a root
		// that is a link is not read.
		if filepath.Clean(r) != filepath.Clean(root) && !s.inBoxState(r) && !isLink(r) {
			others = append(others, r)
		}
	}
	for _, r := range others {
		if r == "" {
			continue
		}
		// Case-folded: on a disk that ignores case two spellings are one folder.
		if o, err := filepath.EvalSymlinks(r); err == nil && (within(o, real, true) || within(real, o, true)) {
			return false
		}
	}
	return true
}

func isLink(p string) bool {
	fi, err := os.Lstat(filepath.Clean(p))
	return err == nil && fi.Mode()&fs.ModeSymlink != 0
}

// expandRoots lists the roots as they are on disk now. Roots are glob patterns,
// expanded on every pass so an agent account or box created after startup is
// ingested without a restart. A literal path is a pattern that matches itself.
func (s *Service) expandRoots() []string {
	var roots []string
	for _, pat := range s.roots {
		matches, err := filepath.Glob(pat)
		if err != nil { // malformed pattern: treat as a literal path
			matches = []string{pat}
		}
		roots = append(roots, matches...)
	}
	return roots
}

// spellings is path, and every other path a pass over roots reads the same
// file under: ~/.claude or its projects can be a link into a folder that
// another root names. The store keys a file by the path it was read under.
func (s *Service) spellings(path string, roots []string) []string {
	out := []string{path}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path)) // path itself may not exist yet
	if err != nil {
		return out
	}
	read := map[string]os.FileInfo{}
	for _, r := range roots {
		if isLink(r) && !s.followOwn(r, roots) {
			continue // no pass reads it
		}
		if fi, err := os.Stat(r); err == nil {
			read[r] = fi
		}
	}
	for above := dir; ; above = filepath.Dir(above) {
		if fi, err := os.Stat(above); err == nil {
			for r, rfi := range read {
				p := filepath.Join(r, strings.TrimPrefix(dir, above), filepath.Base(path))
				if os.SameFile(fi, rfi) && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
		if above == filepath.Dir(above) {
			return out
		}
	}
}

// HoldUntil lets no pass run before over is closed: Ingest returns ErrIngestBusy
// and Start waits. Paused does not: what holds the passes off may be moving
// transcripts. Call it before Start.
func (s *Service) HoldUntil(over <-chan struct{}) { s.hold = over }

// Ingest runs one full pass over all roots. It is serialized: a call made while
// another pass is running, or Paused, returns ErrIngestBusy immediately rather than racing it
// (which would double-count — see ErrIngestBusy). Concurrent READS are unaffected
// (SQLite WAL). Both the daily ticker and the POST /ingest handler funnel here, so
// a "Re-scan" click during the multi-minute startup scan is refused, not raced.
func (s *Service) Ingest() (IngestStats, error) {
	if s.hold != nil {
		select {
		case <-s.hold:
		default:
			return IngestStats{}, ErrIngestBusy
		}
	}
	select {
	case s.pass <- struct{}{}:
	default:
		return IngestStats{}, ErrIngestBusy
	}
	defer func() { <-s.pass }()
	if !s.seeded {
		// Once per process, before the first pass: sessions counted by an older
		// version get their runtime from the path alone. It only inserts where
		// no row exists, so doing it again would change nothing.
		if n, err := s.store.SeedLegacyDims(s.classify); err != nil {
			log.Printf("analytics: seeding session dims: %v", err)
		} else {
			s.seeded = true
			if n > 0 {
				log.Printf("analytics: seeded %d legacy session dims", n)
			}
		}
	}
	s.store.beginPass()
	defer s.store.endPass()
	var st IngestStats
	roots := s.expandRoots()
	for _, root := range roots {
		if s.inBoxState(root) {
			ingestBoxRoot(s.store, s.boxState, root, s.classify, &st)
			continue
		}
		if s.followOwn(root, roots) {
			// A trailing slash makes the walk start at the folder the link leads
			// to (POSIX path resolution, Linux and macOS alike). The paths under
			// it, which are the store keys, stay as root is spelled.
			// The folder may be anywhere, so one file is capped like a box's.
			ingestRootMax(s.store, root+string(filepath.Separator), boxMaxReadPerPass, s.classify, &st)
			continue
		}
		ingestRoot(s.store, root, s.classify, &st)
	}
	s.resolvePending()
	s.refreshCosts()
	return st, nil
}

// Paused runs fn while no ingest pass runs and none can start (Ingest returns
// ErrIngestBusy). It waits for a running pass, until ctx ends. fn gets move,
// to call before a transcript, or a folder of them, is renamed from from to to:
// it counts what no pass has read there yet, then carries the read offsets
// (Store.MovePathPrefix) to each path under which a pass will read the file.
// Counting first makes a move that stops while a transcript has both names
// harmless: the next pass finds nothing new under either. fn must not call
// Ingest or Paused.
func (s *Service) Paused(ctx context.Context, fn func(move func(from, to string) error) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.pass <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.pass }()
	roots := s.expandRoots()
	return fn(func(from, to string) error {
		s.countBelow(from)
		for _, p := range s.spellings(to, roots) {
			if err := s.store.MovePathPrefix(from, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// countBelow counts the unread bytes of the transcript at path, or of each one
// in the folder path, as a pass would. Only for the host's own roots, never a
// box's. A failure is logged: the offsets are carried as they are, and the
// next pass reads the rest at the new name.
func (s *Service) countBelow(path string) {
	if s.carryOnly {
		return
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		info, rel, ok := s.classify(p)
		if !ok || info.Runtime != "host" {
			return nil
		}
		project := projectFromRel(rel)
		if project == "" {
			return nil
		}
		var st IngestStats
		if err := ingestFile(s.store, p, project, info, &st); err != nil {
			log.Printf("analytics: ingest %q before its move: %q", p, err.Error())
		}
		return nil
	})
}

// Start runs an initial ingest, then re-ingests every interval until ctx is done.
// It blocks; run it in its own goroutine.
func (s *Service) Start(ctx context.Context) {
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			return
		}
	}
	stats, _ := s.Ingest()
	log.Printf("analytics: initial ingest — %d files, %d scanned, %d bytes, %d errors",
		stats.Files, stats.Scanned, stats.BytesRead, stats.Errors)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			stats, err := s.Ingest()
			if err != nil {
				log.Printf("analytics: scheduled ingest skipped: %v", err)
				continue
			}
			// Every couple of minutes: say nothing about a pass that found nothing.
			if stats.Files > 0 || stats.Errors > 0 {
				log.Printf("analytics: ingest — %d files, %d bytes, %d errors",
					stats.Files, stats.BytesRead, stats.Errors)
			}
		}
	}
}

func (s *Service) Close() error { return s.store.Close() }

// Query pass-throughs (the web layer never touches the store directly).

func (s *Service) ByDayModel(from, to string, w Where) ([]DayModelRow, error) {
	return s.store.ByDayModel(from, to, w)
}
func (s *Service) ByModel(from, to string, w Where) ([]ModelRow, error) {
	return s.store.ByModel(from, to, w)
}
func (s *Service) EstInRange(from, to string, w Where) (float64, error) {
	return s.store.EstInRange(from, to, w)
}
func (s *Service) ByProject(from, to string, w Where) ([]ProjectRow, error) {
	return s.store.ByProject(from, to, w)
}
func (s *Service) Sessions(from, to string, limit int, w Where) ([]SessionRow, error) {
	return s.store.Sessions(from, to, limit, w)
}
func (s *Service) SessionCosts(from, to string, w Where) ([]SessionAggRow, error) {
	return s.store.SessionCosts(from, to, w)
}
func (s *Service) SessionModelCosts(from, to string, w Where) ([]SessionModelCost, error) {
	return s.store.SessionModelCosts(from, to, w)
}
func (s *Service) Workspaces(from, to string, w Where) ([]WorkspaceRow, error) {
	return s.store.Workspaces(from, to, w)
}
func (s *Service) Drivers(from, to string, w Where) (DriversResp, error) {
	return s.store.Drivers(from, to, w)
}
func (s *Service) WhereOptions(from, to string) ([]WhereOption, error) {
	return s.store.WhereOptions(from, to)
}
func (s *Service) Tools(from, to string, limit int, w Where) ([]ToolRow, error) {
	return s.store.Tools(from, to, limit, w)
}

// DefaultRoots are the transcript roots used when the config sets none: the
// host's ~/.claude/projects (all host and direct usage, the bulk), each box
// home's projects dir, each profile's conversations folder that boxes mount
// over it (#330), and each agent account's projects dir. Glob patterns,
// expanded on every ingest, so boxes, folders and accounts made while the
// daemon runs are picked up. Roots under <dataDir>/boxstate are walked through
// an os.Root (SetBoxState).
func DefaultRoots(home, dataDir string) []string {
	return []string{
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(dataDir, "boxstate", "*", ".claude", "projects"),
		filepath.Join(dataDir, "boxstate", ".conversations", "*"),
		filepath.Join(dataDir, "accounts", "*", "claude", "projects"),
	}
}

// CarryOffsets gives the transcript (or folder of transcripts) about to move
// from from to to the read offsets stored for from (Store.RewritePathPrefix), so
// the next pass does not count it again under its new path. The box layer calls
// it before each move it makes out of a box home into a conversations folder
// (#330). It does not wait for a running pass (waiting would hold up the
// spawn): the carried offsets also go into that pass's state cache, so when it
// reaches the new path it reads on from them, not from 0. Accepted: a pass
// that is loading its cache at the very moment of the carry misses it and
// counts the moved file's totals again, once. Its drivers count once too if
// the file is not yet backfilled; if it is already backfilled, its drivers
// double along with the rollup totals.
func (s *Service) CarryOffsets(from, to string) error {
	_, err := s.store.RewritePathPrefix(from, to)
	return err
}
