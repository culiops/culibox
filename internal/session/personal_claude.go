package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// those of an ended one being restarted, and what Claude Code's own registry
// (sessions/<pid>.json) says of any live process, whoever started it. Where a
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
			for _, sid := range append(s.claudeSessionIDs[:len(s.claudeSessionIDs):len(s.claudeSessionIDs)], s.claudeSessionID) {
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
	home, sc := m.home, m.sidecar
	var ids []string
	for id, s := range m.sessions {
		s.mu.Lock()
		if s.status == statusExited && s.claudeSessionID == sid && s.ConfigDir == dir {
			s.ConfigDir = ""
			ids = append(ids, id)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, id := range ids {
		if sc != nil {
			sc.setConfigDir(id, "")
		}
		m.transcriptMoved(id, filepath.Join(dir, "projects"), filepath.Join(home, ".claude", "projects"))
	}
}

// chatMoveWait bounds how long a Restart waits for its chat to move.
const chatMoveWait = 20 * time.Second

// moveChatFirst brings the chat a Host start resumes into the default config
// folder, where that start looks for it, when it is still in the old one. An
// error is the refusal the user reads: a start without the move would open an
// empty chat. Not under m.mu.
func (m *Manager) moveChatFirst(sid string) error {
	dir := m.personalDir()
	if dir == "" || sid == "" {
		return nil
	}
	here, err := chatIn(dir, sid)
	if err == nil && !here {
		m.ChatMoved(sid) // a crash can lose the mover's own call
		return nil
	}
	if err == nil {
		err = m.moveChat(dir, sid)
	}
	if err != nil {
		log.Printf("session: chat %s stays in the old account folder, so its restart is refused: %v", sid, err)
		return box.WithNext(errors.New("this session's chat could not be moved to your own Claude folder yet, so it was not started: it would open empty. "+
			"The chat is safe. If another Host session from before the accounts were combined is still open, end it, then try again"), box.NextRetry)
	}
	m.ChatMoved(sid)
	return nil
}

func (m *Manager) moveChat(dir, sid string) error {
	h := m.personal.Load()
	if h == nil || h.MoveNow == nil {
		return errors.New("nothing here can move it")
	}
	// The restart that waits for this move is what would keep the chat in use.
	var waiting []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.restarting && s.claudeSessionID == sid && s.ConfigDir == dir {
			s.chatMoving = true
			waiting = append(waiting, s)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	defer func() {
		for _, s := range waiting {
			s.mu.Lock()
			s.chatMoving = false
			s.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), chatMoveWait)
	defer cancel()
	if err := h.MoveNow(ctx, sid); err != nil {
		return err
	}
	// The mover leaves a chat in use, or one whose name is taken, without an error.
	if here, err := chatIn(dir, sid); err != nil {
		return err
	} else if here {
		return errors.New("it is in use, or its name is taken")
	}
	return nil
}

// chatIn reports whether a project folder of the config folder dir holds chat
// sid. Every one is asked: a worktree's chat is not in the session's own.
func chatIn(dir, sid string) (bool, error) {
	if !sessionIDRe.MatchString(sid) {
		return false, errors.New("not a chat id")
	}
	projects := filepath.Join(dir, "projects")
	ents, err := os.ReadDir(projects)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range ents {
		_, err := os.Lstat(filepath.Join(projects, e.Name(), sid+".jsonl"))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return false, err
		}
	}
	return false, nil
}

// movedChatPath is where the ended session's transcript is when it is no longer
// at path under the old config folder claudeDir and nobody told the session: the
// same place under the default folder. "" when that is not the case.
func (m *Manager) movedChatPath(claudeDir, home, path string) string {
	if home == "" || claudeDir == "" || claudeDir != m.personalDir() {
		return ""
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	rel, err := filepath.Rel(claudeDir, path)
	if err != nil {
		return ""
	}
	p := filepath.Join(home, ".claude", rel)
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
