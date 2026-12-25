package account

// One personal account: the default account can hold the token boxes sign in
// with, and an install with the claude-box account that init made can combine
// it into default. Both are kept in PersonalFile, not in default-account.json:
// an older build rewrites that file whole when its tick changes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const (
	// BoxAccount is the account init made for the box token. On a combined
	// install it is another name for default.
	BoxAccount = "claude-box"
	// PersonalFile holds default's token pointer and the Combine record,
	// 0600, in the data dir.
	PersonalFile = "personal-account.json"

	personalVersion = 1
)

// CombineResult is what Combine did: counts and names, never content.
type CombineResult struct {
	Chats   int      `json:"chats"`
	Waiting int      `json:"waiting"`
	Taken   []string `json:"taken,omitempty"`
	// InheritOff: the two accounts differed on the inherit tick, so it is off.
	InheritOff bool     `json:"inherit_off"`
	KeptAside  []string `json:"kept_aside,omitempty"`
	// NotesLeft counts the projects whose memory notes are still in claude-box's
	// folder. culibox doctor says why.
	NotesLeft int `json:"notes_left,omitempty"`
	// Blocked is why the Waiting chats cannot move, "" when their sessions only
	// have to end: BlockedUsageData.
	Blocked string    `json:"blocked,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// BlockedUsageData: ErrUsageData.
const BlockedUsageData = "usage_data"

// Personal is PersonalFile.
type Personal struct {
	Version int `json:"version"`
	// TokenSecret is the store id of default's token: TokenID(Default), or
	// TokenID(BoxAccount) once combined. "" is no token.
	TokenSecret string `json:"token_secret,omitempty"`
	// LoginAside marks the machine's own sign-in the person set aside for the
	// token, after the agent's service refused it: a digest of what the agent
	// says about that sign-in, never a credential. Another sign-in has another
	// mark, so it is used again. The key is where a project's agent looks for it
	// (launcher.SignIn.Scope): another program or folder can have another one.
	LoginAside   map[string]string `json:"login_aside,omitempty"`
	Combined     bool              `json:"combined,omitempty"`
	CombinedAt   time.Time         `json:"combined_at,omitzero"`
	KeptSeparate bool              `json:"kept_separate,omitempty"`
	Done         bool              `json:"done,omitempty"`
	Result       CombineResult     `json:"result"`
}

// Canonical is the account name stands for: default for "", and for BoxAccount
// once combined.
func (p Personal) Canonical(name string) string {
	if name == "" || (p.Combined && name == BoxAccount) {
		return Default
	}
	return name
}

func (p Personal) clone() Personal {
	p.Result.Taken = slices.Clone(p.Result.Taken)
	p.Result.KeptAside = slices.Clone(p.Result.KeptAside)
	p.LoginAside = maps.Clone(p.LoginAside)
	return p
}

// defaultTokenAllowed reports whether id is a store id default may point at.
// No other store value can be named, so none can be injected as its token.
func defaultTokenAllowed(id string, combined bool) bool {
	return id == TokenID(Default) || (combined && id == TokenID(BoxAccount))
}

// ReadPersonal reads dataDir's PersonalFile for the CLI and doctor, without
// opening the account store. A missing or unreadable file is the zero value.
func ReadPersonal(dataDir string) Personal {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return Personal{}
	}
	defer root.Close()
	p, _ := readPersonal(root)
	return p
}

// readPersonal is PersonalFile as root holds it, read as the tick file is. bad
// means something is there that cannot be read as it: the zero value, and the
// next write keeps it aside. A token id default may not name is dropped.
func readPersonal(root *os.Root) (p Personal, bad bool) {
	b, err := readSmallFile(root, PersonalFile)
	if errors.Is(err, fs.ErrNotExist) {
		return Personal{}, false
	}
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err == nil && p.Version != personalVersion {
		err = fmt.Errorf("version %d, this build reads %d", p.Version, personalVersion)
	}
	if err != nil {
		log.Printf("account: %s cannot be read (%v); the default account has no box token until one is saved again", PersonalFile, err)
		return Personal{}, true
	}
	if p.TokenSecret != "" && !defaultTokenAllowed(p.TokenSecret, p.Combined) {
		log.Printf("account: %s names a store value the default account cannot use; it is ignored", PersonalFile)
		p.TokenSecret = ""
	}
	return p, false
}

// takePersonal reads PersonalFile again for a change and holds it until free:
// culibox init can have written default's pointer next to a serve that is up.
// The lock is one on the data folder, for the few writes of this file. A disk
// that has none leaves the time between this read and the write. What is not
// there, or cannot be read, changes nothing. The caller holds s.mu.
func (s *Store) takePersonal() (free func()) {
	free = func() {}
	if d, err := s.root.Open("."); err == nil {
		// Closing it frees the lock.
		free = func() { d.Close() }
		for errors.Is(syscall.Flock(int(d.Fd()), syscall.LOCK_EX), syscall.EINTR) {
		}
	}
	if _, err := s.root.Lstat(PersonalFile); err == nil {
		if p, bad := readPersonal(s.root); !bad {
			s.personal.Store(&p)
			s.personalBad = false
		}
	}
	return free
}

// writePersonalLocked replaces PersonalFile with p and takes p as the state. The
// caller made p from what takePersonal read, and still holds the file.
func (s *Store) writePersonalLocked(p Personal) error {
	p.Version = personalVersion
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if s.personalBad {
		if err := s.root.Rename(PersonalFile, PersonalFile+".bad"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("account: keeping aside %s: %w", PersonalFile, err)
		}
		s.personalBad = false
	}
	if err := writeFileAtomic(s.root, PersonalFile, b, 0o600); err != nil {
		return fmt.Errorf("account: writing %s: %w", PersonalFile, err)
	}
	s.personal.Store(&p)
	return nil
}

// personalNow is what PersonalFile says, as the last write left it. It takes no
// lock: the session list asks under a lock of its own, once a second, and s.mu is
// held for a whole memory merge. What it returns shares its slices: clone them
// before a change.
func (s *Store) personalNow() Personal { return *s.personal.Load() }

// Personal is the pointer and the Combine record. Like Canonical and
// CombinedDir it never waits for the Store's lock.
func (s *Store) Personal() Personal {
	return s.personalNow().clone()
}

// Canonical is Personal.Canonical.
func (s *Store) Canonical(name string) string {
	return s.personalNow().Canonical(name)
}

// DefaultTokenID is the store id a new token for default is saved under: the
// one in use, else default's own.
func (s *Store) DefaultTokenID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.personalNow().TokenSecret != "" {
		return s.personalNow().TokenSecret
	}
	return TokenID(Default)
}

// SetDefaultToken points default at the store value id, "" at none. Only the
// pointer is written; the value is the caller's.
func (s *Store) SetDefaultToken(id string) (Resolved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.takePersonal()()
	if id != "" && !defaultTokenAllowed(id, s.personalNow().Combined) {
		return Resolved{}, fmt.Errorf("account: the default account cannot use the store value %q", id)
	}
	p := s.personalNow()
	p.TokenSecret = id
	if id == "" {
		p.LoginAside = nil // nothing is left to stand in for it
	}
	if err := s.writePersonalLocked(p); err != nil {
		return Resolved{}, err
	}
	return s.defaultLocked(), nil
}

// ErrNoToken: the default account has no token, so nothing can stand in for a login.
var ErrNoToken = errors.New("account: the default account has no token")

// SetLoginAside records mark in Personal.LoginAside, for the token there is now:
// ErrNoToken without one, or a token saved later would take over unasked.
func (s *Store) SetLoginAside(scope, mark string) error {
	none := false
	err := s.changeLoginAside(func(m map[string]string) {
		if none = s.personalNow().TokenSecret == ""; !none {
			m[scope] = mark
		}
	})
	if err == nil && none {
		return ErrNoToken
	}
	return err
}

// DropLoginAside takes mark out again when scope still has it: another sign-in is
// there now. dropped is whether it did.
func (s *Store) DropLoginAside(scope, mark string) (dropped bool, err error) {
	err = s.changeLoginAside(func(m map[string]string) {
		if m[scope] == mark {
			delete(m, scope)
			dropped = true
		}
	})
	return dropped && err == nil, err
}

// ClearLoginAside uses the machine's own sign-in again, everywhere.
func (s *Store) ClearLoginAside() error {
	return s.changeLoginAside(func(m map[string]string) { clear(m) })
}

func (s *Store) changeLoginAside(change func(map[string]string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.takePersonal()()
	p := s.personalNow()
	m := maps.Clone(p.LoginAside) // what personalNow returns is shared
	if m == nil {
		m = map[string]string{}
	}
	change(m)
	if maps.Equal(m, p.LoginAside) {
		return nil
	}
	p.LoginAside = m
	return s.writePersonalLocked(p)
}

// initShapedLocked is the claude-box account as init made it: a Claude account
// with its own token, whatever its inherit tick. No other account is combined.
func (s *Store) initShapedLocked() (Account, bool) {
	a, ok := s.byName[BoxAccount]
	return a, ok && a.Provider == ProviderClaude && a.TokenSecret == TokenID(BoxAccount)
}

func (s *Store) combineOfferLocked() string {
	if _, ok := s.initShapedLocked(); !ok || s.personalNow().Combined || s.defaultInAccounts() {
		return ""
	}
	if s.personalNow().KeptSeparate {
		return "separate"
	}
	return "offer"
}

// CombineOffer is "offer" (not answered), "separate" (kept separate) or ""
// (no claude-box as init made it, already combined, or the default config
// folder is one of an account).
func (s *Store) CombineOffer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.combineOfferLocked()
}

// HasInitMade reports whether there is a claude-box as init made it that is not
// combined, so it still has a token of its own. Unlike CombineOffer it does not
// ask whether the two can be combined.
func (s *Store) HasInitMade() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.initShapedLocked()
	return ok && !s.personalNow().Combined
}

// KeepSeparate records that claude-box is not to be offered for Combine.
func (s *Store) KeepSeparate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.takePersonal()()
	if s.combineOfferLocked() == "" {
		return errors.New("account: there is no claude-box account to keep separate")
	}
	p := s.personalNow()
	p.KeptSeparate = true
	return s.writePersonalLocked(p)
}

// RecordCombined makes claude-box another name for default, with tokenID ("",
// default's id or claude-box's) as its token. Its row in accounts.json stays.
// When the two accounts differ on the inherit tick, default's is turned off and
// inheritOff is true. That is saved before the tick file is written, and the
// record that combines comes last: a call stopped between those writes is
// completed by the next one, which still reports inheritOff, unless the tick was
// turned on again since. Once combined it changes nothing.
func (s *Store) RecordCombined(tokenID string) (inheritOff bool, err error) {
	if tokenID != "" && !defaultTokenAllowed(tokenID, true) {
		return false, fmt.Errorf("account: the default account cannot use the store value %q", tokenID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.takePersonal()()
	if s.personalNow().Combined {
		return s.personalNow().Result.InheritOff, nil
	}
	box, ok := s.initShapedLocked()
	if !ok {
		return false, errors.New("account: there is no claude-box account to combine")
	}
	if s.defaultInAccounts() {
		return false, fmt.Errorf("account: the default config folder %s is inside the accounts folder", s.defaultDir)
	}
	was := s.defaultInherit
	differ := box.InheritPersonal != s.defaultInherit
	// What a stopped call said counts only while the tick is still off.
	inheritOff = differ || s.personalNow().Result.InheritOff && !s.defaultInherit
	if differ {
		// After the tick write the two can be equal, so say it first. Combined
		// stays false: this alone changes nothing.
		saved := s.personalNow()
		saved.Result.InheritOff = true
		if err := s.writePersonalLocked(saved); err != nil {
			return false, err
		}
		if err := s.writeDefaultInheritLocked(false); err != nil {
			return false, err
		}
	}
	p := s.personalNow()
	p.Combined, p.CombinedAt, p.KeptSeparate = true, time.Now().UTC(), false
	p.TokenSecret, p.Done, p.Result = tokenID, false, CombineResult{InheritOff: inheritOff}
	if beforeCombinedRecord != nil {
		beforeCombinedRecord()
	}
	if err := s.writePersonalLocked(p); err != nil {
		if s.defaultInherit != was { // the caller says nothing was changed
			if berr := s.writeDefaultInheritLocked(was); berr != nil {
				log.Printf("account: default's inherit tick stays off after a Combine that failed: %v", berr)
			}
		}
		return false, err
	}
	return inheritOff, nil
}

// SaveCombineResult records how far Combine is. InheritOff is RecordCombined's
// and stays once set.
func (s *Store) SaveCombineResult(done bool, r CombineResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.takePersonal()()
	if !s.personalNow().Combined {
		return errors.New("account: not combined")
	}
	p := s.personalNow()
	r.InheritOff = r.InheritOff || p.Result.InheritOff
	p.Done, p.Result = done, r
	p = p.clone()
	return s.writePersonalLocked(p)
}

// DefaultDir is the default account's config folder. It takes no lock.
func (s *Store) DefaultDir() string { return s.defaultDir }

// defaultInAccounts reports whether the default config folder is, or is inside,
// the accounts folder: serve was started with an account's CLAUDE_CONFIG_DIR. An
// account's memory would then be merged into itself or into another account's.
func (s *Store) defaultInAccounts() bool {
	accounts, err := os.Stat(s.accountsRoot)
	if err != nil || s.defaultDir == "" {
		return false
	}
	p, err := filepath.Abs(s.defaultDir)
	if err != nil {
		return false
	}
	// Folder by folder up, by what each is: a link, or another letter case on a
	// disk that ignores it, is the same folder. A part that is missing is skipped.
	for {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if fi, err := os.Stat(p); err == nil && os.SameFile(fi, accounts) {
			return true
		}
		up := filepath.Dir(p)
		if up == p {
			return false
		}
		p = up
	}
}

// beforeCombinedRecord lets a test act between the tick write and the record.
var beforeCombinedRecord func()

// CombinedDir is the config dir the combined claude-box ran in, "" when not
// combined.
func (s *Store) CombinedDir() string {
	if !s.personalNow().Combined {
		return ""
	}
	return filepath.Join(s.Root(BoxAccount), "claude")
}
