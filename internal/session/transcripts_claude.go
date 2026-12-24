package session

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf16"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/launcher"
)

// Where a boxed session's Claude Code transcripts are on the host (#330). A box
// created since #330 mounts its profile's conversations folder over the home's
// projects dir, so the transcripts are in the folder; a box from before writes
// in its home, and a home adopted only in part keeps the rest there. Every read
// of either goes through an os.Root on it (boxread): boxes write both.

// transcriptRoot is one place a boxed session's transcripts may be: dir is
// opened as the root of every read, rel is the projects dir inside it ("." for a
// conversations folder). The zero value is "nowhere".
type transcriptRoot struct{ dir, rel string }

// projectRel is the path of a workspace's project dir under r's root.
func (r transcriptRoot) projectRel(cwd string) string {
	return filepath.Join(r.rel, projectSlug(filepath.Clean(cwd)))
}

// chatRel is the path under r's root of the transcript a start in cwd resumes.
func (r transcriptRoot) chatRel(cwd, sid string) string {
	return filepath.Join(r.rel, projectDirName(filepath.Clean(cwd)), sid+".jsonl")
}

// boxTranscriptRoots are the places to look for the transcripts of a session in
// box boxName under stateDir, in order: the conversations folder of key (when it
// is one), then the box home. The first is the one the box's claude sees.
func boxTranscriptRoots(stateDir, boxName, key string) []transcriptRoot {
	home := transcriptRoot{boxHome(stateDir, boxName), filepath.Join(".claude", "projects")}
	if !box.ValidConversationsKey(key) {
		return []transcriptRoot{home}
	}
	return []transcriptRoot{{box.ConversationsDir(stateDir, key), "."}, home}
}

// boxTranscriptKey is the key of the conversations folder box name mounts, as
// the box layer reports it, or "" (none, a box layer that cannot tell, or an
// answer that is not a key).
func boxTranscriptKey(boxes Boxes, name string) string {
	ck, ok := boxes.(interface{ ConversationsKeyOf(string) string })
	if !ok {
		return ""
	}
	if k := ck.ConversationsKeyOf(name); box.ValidConversationsKey(k) {
		return k
	}
	return ""
}

// takeKeptNews asks the box layer which folders kept for the store key (the
// key of the conversations folder the box mounts) are new, and marks them told.
// nil for a host spawn (no key), or a box layer that cannot tell.
func takeKeptNews(boxes Boxes, key string) []string {
	if key == "" || boxes == nil {
		return nil
	}
	kn, ok := boxes.(interface{ TakeKeptNews(string) []string })
	if !ok {
		return nil
	}
	return kn.TakeKeptNews(key)
}

// derivedTranscriptKey is the conversations folder key of a boxed session
// record from before #330, which kept none: the box layer's key for the
// record's workspace (real path), account and profile, the inputs and
// normalisation Wrap uses. When that box's next container is created, the
// home's conversations move into that folder, and without the key the
// session's peek, timeline and usage would look only in the home. "" when the
// box layer cannot tell, the workspace is not known, or it is no key. The home
// stays the fallback root, so a wrong guess hides nothing.
func derivedTranscriptKey(boxes Boxes, workspace, account, profile string) string {
	kf, ok := boxes.(interface {
		ConversationsKeyFor(workspace, account, profile string) string
	})
	if !ok || workspace == "" {
		return ""
	}
	if k := kf.ConversationsKeyFor(workspace, account, profile); box.ValidConversationsKey(k) {
		return k
	}
	return ""
}

// transcriptPathIn finds a boxed session's transcript by its conversation id.
// It never trusts what is in a root, and it never guesses across sessions: only
// <sid>.jsonl in the project dir of each cwd form c, in each root in order, and
// sid must be a valid session id. Not found means no transcript. The registry is
// skipped for an exited session, so this is what keeps a fresh or exited session
// from showing another session's file from the same box. It stats at most two
// paths per cwd form and root and never lists a directory.
//
// cwds are the session's spawn-dir forms (cwdFormsOf): the box runs claude with
// -w <resolved>, so the slug may be of the symlink-resolved path. One os.Root per
// root dir; both checks use root.Lstat (confined, no final-symlink follow, never
// blocks), and the winner is opened later, through boxread (openTranscript),
// which re-checks it with fstat. The returned path is absolute under that root.
func transcriptPathIn(roots []transcriptRoot, cwds []string, sid string) (string, bool) {
	if !sessionIDRe.MatchString(sid) {
		return "", false
	}
	for _, tr := range roots {
		if p, ok := transcriptPathInRoot(tr, cwds, sid); ok {
			return p, true
		}
	}
	return "", false
}

func transcriptPathInRoot(tr transcriptRoot, cwds []string, sid string) (string, bool) {
	root, err := os.OpenRoot(tr.dir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	for _, c := range cwds {
		relDir := tr.projectRel(c)
		// A slug dir that is itself a symlink (even one staying inside the root)
		// is refused: Lstat does not follow the final component.
		if fi, err := root.Lstat(relDir); err != nil || !fi.IsDir() {
			continue
		}
		rel := filepath.Join(relDir, sid+".jsonl")
		if fi, err := root.Lstat(rel); err == nil && fi.Mode().IsRegular() {
			return filepath.Join(tr.dir, rel), true
		}
	}
	return "", false
}

// boxedTranscriptPath is the validated entry's transcript, or "" when none of
// the candidates opens as a regular file inside its root: for each root in
// order, the registry cwd's project dir first (2.1.286 moves the transcript into
// a worktree's), then each spawn form's. Named by sessionId, so never a
// sibling's file. The slug is derived from a cleaned absolute path by a
// character-class replace, so it can never traverse.
func boxedTranscriptPath(roots []transcriptRoot, e claudeRegEntry, cwds []string) string {
	dirs := append([]string{filepath.Clean(e.Cwd)}, cwds...)
	for _, tr := range roots {
		for _, d := range dirs {
			rel := filepath.Join(tr.projectRel(d), e.SessionID+".jsonl")
			if f, _, ok := boxread.Open(tr.dir, rel); ok {
				f.Close()
				return filepath.Join(tr.dir, rel)
			}
		}
	}
	return ""
}

// Why a look for a transcript did not find it, for the log.
const (
	chatMissing    = "missing"
	chatUnreadable = "unreadable"
	chatNotAFile   = "not a file"
	chatNoFolder   = "the folder is not known"
)

// resumeGone logs where a conversation that spec must resume was looked for and
// why it does not count, and is ErrResumeGone. Never anything of what a file holds.
func resumeGone(spec launcher.SpawnSpec, dir, cause string) error {
	log.Printf("session: %s must resume %.60q and was not started: %s (looked in %q)", spec.Agent, spec.Resume, cause, dir)
	return ErrResumeGone
}

// lookCause is why what Lstat said of a transcript that could not be opened
// does not count.
func lookCause(fi os.FileInfo, err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return chatMissing
	case err == nil && !fi.Mode().IsRegular():
		return chatNotAFile
	}
	return chatUnreadable
}

// maxProjectDirName is where Claude Code cuts the name of a project dir.
const maxProjectDirName = 200

// projectDirName is the project dir Claude Code keeps the chats of cwd in:
// projectSlug, and for a longer one its first 200 characters, "-" and a hash of
// cwd (h*31+c over UTF-16 units in 32 bits, its absolute value in base 36).
// Measured with 2.1.357.
func projectDirName(cwd string) string {
	units := utf16.Encode([]rune(cwd))
	name := make([]byte, len(units))
	var h int32
	for i, u := range units {
		h = h*31 + int32(u)
		name[i] = '-'
		if u < 128 && !slugNonAlnum.Match([]byte{byte(u)}) {
			name[i] = byte(u)
		}
	}
	if len(name) <= maxProjectDirName {
		return string(name)
	}
	return string(name[:maxProjectDirName]) + "-" + strconv.FormatInt(max(int64(h), -int64(h)), 36)
}

// agentConfigDir is the config folder an agent started in cwd with env reads:
// CLAUDE_CONFIG_DIR, else .claude in HOME. "" when env names neither.
func agentConfigDir(env []string, cwd string) string {
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	if home := envValue(env, "HOME"); dir == "" && home != "" {
		dir = filepath.Join(home, ".claude")
	}
	if dir != "" && !filepath.IsAbs(dir) {
		dir = filepath.Join(cwd, dir)
	}
	return dir
}

// hostTranscriptGone is why sid's transcript is not a file the agent can read in
// the config folder configDir, in the project dir of one of the spawn cwd forms;
// "" when it is. A link in its place is not a file.
func hostTranscriptGone(configDir, sid string, cwds []string) string {
	if configDir == "" {
		return chatNoFolder
	}
	cause := chatMissing
	for _, c := range cwds {
		p := filepath.Join(configDir, "projects", projectDirName(filepath.Clean(c)), sid+".jsonl")
		fi, err := os.Lstat(p)
		if err == nil && fi.Mode().IsRegular() {
			// Never waits, should the file become a pipe in between.
			if f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
				return ""
			}
		}
		if why := lookCause(fi, err); why != chatMissing {
			cause = why
		}
	}
	return cause
}

// chatElsewhere reports whether sid's transcript is a file in another project
// folder under projects, a path in configDir: the chat of a session that moved to a
// worktree is in that one's, and the agent finds an id in any of them (measured
// with 2.1.357). No link in projects is followed, and none on the way to it leads
// out of configDir.
func chatElsewhere(configDir, projects, sid string) bool {
	if configDir == "" || !sessionIDRe.MatchString(sid) {
		return false
	}
	top, err := os.OpenRoot(configDir)
	if err != nil {
		return false
	}
	defer top.Close()
	root, err := top.OpenRoot(projects)
	if err != nil {
		return false
	}
	defer root.Close()
	_, found := findPastIn(root, "", nil, sid, func(root *os.Root, _, rel string) (pastText, error) {
		f, _, ok := boxread.OpenIn(root, rel)
		if !ok {
			return pastText{}, errNotAFile
		}
		return pastText{}, f.Close()
	})
	return found == pastThere
}

var errNotAFile = errors.New("not a file that can be read")

// hostChatGone is hostTranscriptGone for a resume that demands its conversation:
// one that is only in another project folder of configDir is there.
func hostChatGone(configDir, sid string, cwds []string) string {
	cause := hostTranscriptGone(configDir, sid, cwds)
	// The agent looks in its own folder first: what is wrong there stays wrong. The
	// person's own projects folder can be a link.
	if cause == chatMissing && chatElsewhere(filepath.Join(configDir, "projects"), ".", sid) {
		return ""
	}
	return cause
}

// boxedChatGone is hostChatGone for what a box mounts, tr.
func boxedChatGone(tr transcriptRoot, sid string, cwds []string) string {
	cause := boxedTranscriptGone(tr, sid, cwds)
	if cause == chatMissing && chatElsewhere(tr.dir, tr.rel, sid) {
		return ""
	}
	return cause
}

// noTranscript reports whether surely nothing under the config folder configDir is
// named as sid's transcript, in any project folder: a chat that moved to a
// worktree is in that one's. Whatever cannot be looked at may hold it.
func noTranscript(configDir, sid string) bool {
	if configDir == "" || !sessionIDRe.MatchString(sid) {
		return false
	}
	if _, err := os.Stat(configDir); err != nil {
		return false
	}
	projects := filepath.Join(configDir, "projects")
	if _, err := os.Lstat(projects); err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	ents, err := os.ReadDir(projects)
	if err != nil {
		return false
	}
	for _, e := range ents {
		dir := filepath.Join(projects, e.Name())
		if _, err := os.Stat(dir); err != nil {
			return false // a link to nothing, for now
		}
		if _, err := os.Lstat(filepath.Join(dir, sid+".jsonl")); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return false
		}
	}
	return true
}

// boxedTranscriptGone is why boxedTranscriptPresent says no, "" when it says yes.
func boxedTranscriptGone(tr transcriptRoot, sid string, cwds []string) string {
	if boxedTranscriptPresent(tr, sid, cwds) {
		return ""
	}
	if tr.dir == "" {
		return chatNoFolder
	}
	root, err := os.OpenRoot(tr.dir)
	if err != nil {
		return lookCause(nil, err)
	}
	defer root.Close()
	for _, c := range cwds {
		if why := lookCause(root.Lstat(tr.chatRel(c, sid))); why != chatMissing {
			return why
		}
	}
	return chatMissing
}

// chatGoneEarly is why no box started for (cwd, key) can have sid's transcript,
// and the folder that was looked in; "" when one has it or may have it, which the
// look after Wrap settles. A new box mounts the conversations folder of (cwd,
// key.Account, profile). Two boxes can have the chat when that folder does not: one
// from before such folders, whose home Wrap empties into it, and a live one that
// another project started and that mounts that one's folder. ownBox is a box of
// the session's own, which is neither. mayGrant says key lacks the grants of the
// Library entries, so it does not name the box yet.
func (m *Manager) chatGoneEarly(boxes Boxes, cwd, sid, profile string, key box.BoxKey, ownBox, mayGrant bool) (dir, cause string) {
	ck := derivedTranscriptKey(boxes, boxMountOf(cwd), key.Account, profile)
	if ck == "" {
		return "", ""
	}
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return "", chatNoFolder
	}
	cwds := cwdFormsOf(cwd)
	dir = box.ConversationsDir(stateDir, ck)
	cause = boxedChatGone(transcriptRoot{dir, "."}, sid, cwds)
	if cause == "" || ownBox {
		return dir, cause
	}
	name, err := boxes.BoxName(cwd, key)
	if err != nil || mayGrant || m.boxInUse(name) || boxedChatGone(boxTranscriptRoots(stateDir, name, "")[0], sid, cwds) == "" {
		return "", ""
	}
	return dir, cause
}

// boxInUse reports whether a session that has not ended runs in box name.
func (m *Manager) boxInUse(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		s.mu.Lock()
		live := s.Box == name && s.status != statusExited
		s.mu.Unlock()
		if live {
			return true
		}
	}
	return false
}

// boxedTranscriptPresent reports whether sid's transcript is in tr for one of
// the spawn cwd forms (C1: that project dir only). The only read is
// boxread.Open, which refuses a symlink, a non-regular file and any path out of
// tr's root; the file is closed again at once. The zero tr is "no".
func boxedTranscriptPresent(tr transcriptRoot, sid string, cwds []string) bool {
	if tr.dir == "" || !sessionIDRe.MatchString(sid) {
		return false
	}
	for _, c := range cwds {
		if f, _, ok := boxread.Open(tr.dir, tr.chatRel(c, sid)); ok {
			f.Close()
			return true
		}
	}
	return false
}

// readRoot is the root dir of l.roots that path is under, and path relative to
// it; ok is false when it is under none of them.
func (l located) readRoot(path string) (dir, rel string, ok bool) {
	for _, tr := range l.roots {
		r, err := filepath.Rel(tr.dir, path)
		if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			continue
		}
		return tr.dir, r, true
	}
	return "", "", false
}
