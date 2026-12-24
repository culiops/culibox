package session

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
)

// Host chats of the combined account move from its old config folder to the
// person's own ~/.claude one by one (account.MoveHostChats). This file is the
// session layer's side of that: which chats are in use, what an ended session
// remembers of its chat's folder, and a Restart that needs its chat moved first.

// ChatsInUse is which chats under configDir (a Claude config folder) live Host
// sessions hold: the known conversations of every live session that runs in it,
// those of an ended one being restarted, those a start goes on with, and what
// Claude Code's own registry (sessions/<pid>.json) says of any live process,
// whoever started it. Where a
// chat cannot be told, every project folder counts as in use, and when those
// cannot be listed either it is an error: a caller must then move nothing.
//
// The mover asks inside the usage pause, so this waits for nothing: it takes
// m.mu and s.mu for a snapshot only, and reads files after both are free.
func (m *Manager) ChatsInUse(configDir string) (account.InUse, error) {
	u := account.InUse{IDs: map[string]bool{}, Slugs: map[string]bool{}}
	configDir = filepath.Clean(configDir)
	m.mu.Lock()
	backend, procStart := m.backend, m.procStart
	var live []string // live sessions that may run claude
	for id, s := range m.sessions {
		if s.ConfigDir == "" || filepath.Clean(s.ConfigDir) != configDir {
			continue
		}
		s.mu.Lock()
		running := s.status != statusExited
		if running || s.restarting && !s.chatMoving {
			for _, sid := range append(s.claudeSessionIDs[:len(s.claudeSessionIDs):len(s.claudeSessionIDs)], s.claudeSessionID, s.givenID) {
				if sid != "" {
					u.IDs[sid] = true
				}
			}
		}
		s.mu.Unlock()
		if running && (s.Bin == "" || isClaudeBin(s.Bin)) {
			live = append(live, id)
		}
	}
	for _, c := range m.claims {
		if !c.moving {
			u.IDs[c.id] = true // a start goes on with it, and no session says so yet
		}
	}
	m.mu.Unlock()

	byPid, known := registrySessions(configDir, procStart)
	for _, sid := range byPid {
		u.IDs[sid] = true
	}
	for _, id := range live {
		pid, ok := 0, false
		if pr, is := backend.(PidResolver); is {
			pid, ok = pr.InnerPid(id)
		}
		if _, named := byPid[pid]; !ok || !named {
			known = false // it runs, and nothing says on which chat now
		}
	}
	if known {
		return u, nil
	}
	ents, err := os.ReadDir(filepath.Join(configDir, "projects"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return u, fmt.Errorf("session: which chats are in use cannot be told: %w", err)
	}
	for _, e := range ents {
		u.Slugs[e.Name()] = true
	}
	return u, nil
}

// registrySessions is the conversation of each live process in configDir's
// registry, by pid. ok is false when an entry of a live process, or the folder,
// cannot be read.
func registrySessions(configDir string, procStart procStartFunc) (byPid map[int]string, ok bool) {
	byPid, ok = map[int]string{}, true
	dir := filepath.Join(configDir, "sessions")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return byPid, errors.Is(err, fs.ErrNotExist)
	}
	for _, e := range ents {
		name, isJSON := strings.CutSuffix(e.Name(), ".json")
		pid, err := strconv.Atoi(name)
		if !isJSON || err != nil || pid <= 0 {
			continue
		}
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		b, read := readRegistryFile(filepath.Join(dir, e.Name()))
		var r claudeRegEntry
		if !read || json.Unmarshal(b, &r) != nil || !sessionIDRe.MatchString(r.SessionID) {
			ok = false
			continue
		}
		if procStart != nil {
			if ours, got := procStart(pid); got && otherStart(strings.Trim(string(r.ProcStart), `"`), ours) {
				continue
			}
		}
		byPid[pid] = r.SessionID
	}
	return byPid, ok
}

// otherStart reports whether recorded, Claude Code's start time of a process, is
// surely another start than ours: the pid was used again. A form it does not
// know is not sure, unlike in StartMatches, where a doubt is a mismatch.
func otherStart(recorded, ours string) bool {
	if StartMatches(recorded, ours) {
		return false
	}
	_, ticksErr := strconv.ParseUint(recorded, 10, 64)
	_, ctimeErr := time.Parse(ctimeLayout, strings.Join(strings.Fields(recorded), " "))
	if strings.Contains(ours, ".") { // "<sec>.<usec>", which Claude Code writes as a date
		return ctimeErr == nil
	}
	return ticksErr == nil
}

// ChatMoved tells the ended sessions that hold chat sid in the old folder that
// it is in the default config folder now. The mover calls it under its turn, so
// it must not call the mover. A live session keeps its folder: it runs there.
func (m *Manager) ChatMoved(sid string) {
	dir := m.personalDir()
	if dir == "" || sid == "" {
		return
	}
	m.mu.Lock()
	to, sc := m.defaultClaudeDir(m.home), m.sidecar
	record := to
	if m.home != "" && to == filepath.Join(m.home, ".claude") {
		record = "" // as a default session records it
	}
	var ids []string
	for id, s := range m.sessions {
		s.mu.Lock()
		if s.status == statusExited && s.lastConversationLocked() == sid && s.ConfigDir == dir {
			s.ConfigDir = record
			ids = append(ids, id)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, id := range ids {
		if sc != nil {
			sc.setConfigDir(id, record)
		}
		m.transcriptMoved(id, filepath.Join(dir, "projects"), filepath.Join(to, "projects"))
	}
}

// chatMoveWait bounds how long a Restart waits for its chat to move.
const chatMoveWait = 20 * time.Second

// moveChatFirst brings the chat a Host start resumes into the default config
// folder, where that start looks for it, when the restarted session ran in the
// old one, or a person picked the chat (picked), and it is still there. held is the
// start's claim, which must not keep the chat in use. An error is the refusal the
// user reads: a start without the move would open an empty chat. Not under m.mu.
func (m *Manager) moveChatFirst(sid string, held *claim, picked bool) error {
	dir := m.personalDir()
	if dir == "" || sid == "" {
		return nil
	}
	var waiting []*Session
	m.mu.Lock()
	home := m.home
	def := m.defaultClaudeDir(home)
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.restarting && s.lastConversationLocked() == sid && s.ConfigDir == dir {
			waiting = append(waiting, s)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	if len(waiting) == 0 && !picked {
		return nil
	}
	left, err := chatsLeft(dir, def, sid)
	if err == nil && len(left) > 0 {
		err = m.moveChat(waiting, held, sid)
		// The mover leaves a chat in use, or one whose name is taken, without an error.
		var lookErr error
		if left, lookErr = chatsLeft(dir, def, sid); lookErr == nil && len(left) == 0 {
			err = nil
		} else if err == nil {
			err = cmp.Or(lookErr, errors.New("it is in use, or its name is taken"))
		}
	}
	if err == nil {
		m.ChatMoved(sid) // a crash can lose the mover's own call
		return nil
	}
	log.Printf("session: chat %s stays in the old account folder, so its restart is refused: %v", sid, err)
	for _, slug := range left {
		name := filepath.Join(slug, sid+".jsonl")
		if nameTaken(filepath.Join(dir, "projects", name), filepath.Join(def, "projects", name)) {
			// No retry helps. The folder's name comes last: it can be long, and a
			// long reason is cut.
			return fmt.Errorf("not started: another chat with this session's id is in %s. Both are kept; "+
				"this session's is in %s. To open one, move the other away. Both are in the folder %s",
				underHome(home, filepath.Join(def, "projects")), underHome(home, filepath.Join(dir, "projects")), slug)
		}
	}
	if errors.Is(err, account.ErrUsageData) {
		return box.WithNext(errors.New("this session's chat could not be moved to your own Claude folder yet, so it was not started: it would open empty. "+
			"The chat is safe. The usage database cannot be opened, and a move without it would count the chat's usage twice. "+
			"The command culibox doctor says what to do"), box.NextRetry)
	}
	return box.WithNext(errors.New("this session's chat could not be moved to your own Claude folder yet, so it was not started: it would open empty. "+
		"The chat is safe. If another Host session from before the accounts were combined is still open, end it, then try again"), box.NextRetry)
}

// moveChat asks the mover for chat sid. waiting are the restarts that wait for
// it, held the claim of this start: they are what would keep the chat in use.
func (m *Manager) moveChat(waiting []*Session, held *claim, sid string) error {
	h := m.personal.Load()
	if h == nil || h.MoveNow == nil {
		return errors.New("nothing here can move it")
	}
	mark := func(on bool) {
		for _, s := range waiting {
			s.mu.Lock()
			s.chatMoving = on
			s.mu.Unlock()
		}
		if held != nil {
			m.mu.Lock()
			held.moving = on
			m.mu.Unlock()
		}
	}
	mark(true)
	defer mark(false)
	ctx, cancel := context.WithTimeout(context.Background(), chatMoveWait)
	defer cancel()
	return h.MoveNow(ctx, sid)
}

// chatsLeft is the project folders of the config folder dir that hold chat sid
// where a start in the config folder def does not find the same file. Every one is
// asked: a worktree's chat is not in the session's own. One projects folder that
// both config folders reach (a link) has nothing left to move.
func chatsLeft(dir, def, sid string) ([]string, error) {
	if !sessionIDRe.MatchString(sid) {
		return nil, errors.New("not a chat id")
	}
	projects := filepath.Join(dir, "projects")
	ents, err := os.ReadDir(projects)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var left []string
	for _, e := range ents {
		name := filepath.Join(e.Name(), sid+".jsonl")
		_, err := os.Lstat(filepath.Join(projects, name))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		from, fromErr := os.Stat(filepath.Join(projects, name))
		to, toErr := os.Stat(filepath.Join(def, "projects", name))
		if fromErr != nil || toErr != nil || !os.SameFile(from, to) {
			left = append(left, e.Name())
		}
	}
	return left, nil
}

// nameTaken reports whether something is at to that is not a copy of the chat
// from: the mover then keeps both (account.MoveHostChats). A copy may have grown.
func nameTaken(from, to string) bool {
	ti, err := os.Lstat(to)
	if err != nil {
		return false
	}
	fi, err := os.Lstat(from)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if !ti.Mode().IsRegular() || ti.Size() < fi.Size() {
		return true
	}
	a, err := os.Open(from)
	if err != nil {
		return false
	}
	defer a.Close()
	b, err := os.Open(to)
	if err != nil {
		return false
	}
	defer b.Close()
	x, y := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(a, x)
		if _, err := io.ReadFull(b, y[:n]); err != nil {
			return false
		}
		if !bytes.Equal(x[:n], y[:n]) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// underHome is p as a person writes it, with ~ for the home folder.
func underHome(home, p string) string {
	if rel, err := filepath.Rel(home, p); err == nil && filepath.IsLocal(rel) {
		return "~/" + filepath.ToSlash(rel)
	}
	return p
}

// movedChatPath is where the ended session's transcript is when it is no longer
// at path under the old config folder claudeDir and nobody told the session: the
// same place under the default folder. "" when that is not the case.
func (m *Manager) movedChatPath(claudeDir, home, path string) string {
	def := m.defaultClaudeDir(home)
	if def == "" || claudeDir == "" || claudeDir != m.personalDir() {
		return ""
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	rel, err := filepath.Rel(claudeDir, path)
	if err != nil {
		return ""
	}
	p := filepath.Join(def, rel)
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}

// transcriptMoved follows session id's cached transcript path out of the
// projects folder from into to. The file is the same one, so the parse goes on
// in it; a path that is not there after the move is dropped, and looked up anew.
// Not under m.mu.
func (m *Manager) transcriptMoved(id, from, to string) {
	m.peekForget(id)
	old := m.timelinePath(id)
	if old == "" {
		return
	}
	rel, err := filepath.Rel(from, old)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	p := filepath.Join(to, rel)
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		m.timelineForget(id)
		return
	}
	st := m.timelineFor(id)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.path == old {
		st.path = p
	}
}
