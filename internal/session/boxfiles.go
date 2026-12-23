package session

import (
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/boxread"
)

// BoxFile is one file a boxed session wrote, as read from its box home.
// Box is the box's name (host-chosen), a stable key to order boxes by. Account
// is the account the box's session runs under now (account.Default for a default
// session, and for one recorded under a name combined into it). AccountToken says every
// agent session of that account in the box runs on the account's token. Data is
// untrusted: the caller must validate it.
type BoxFile struct {
	Box          string
	Account      string
	AccountToken bool
	Data         []byte
}

// BoxFiles reads rel (relative to the box home) from every box known to the
// manager, once per distinct (box, account) pair. Live and retained (exited)
// sessions both count. A miss, a symlink, a non-regular file or an oversize file
// is skipped silently (boxread refuses them). The pairs are snapshotted under
// m.mu and all file I/O happens after unlocking.
func (m *Manager) BoxFiles(rel string, max int64) []BoxFile {
	type pair struct{ box, acct string }
	m.mu.Lock()
	stateDir := m.stateDir
	seen := map[pair]bool{}
	var pairs []pair
	// The box has one quota file whichever of its sessions wrote it last.
	onToken, offToken := map[pair]bool{}, map[pair]bool{}
	for _, s := range m.sessions {
		if s.Box == "" {
			continue
		}
		a := m.canonicalAccount(s.Account)
		if a == "" {
			a = account.Default
		}
		p := pair{s.Box, a}
		s.mu.Lock() // lock order m.mu -> s.mu, for agentKind
		agent := s.agentKind
		s.mu.Unlock()
		switch {
		// A claude-box record is from before Combine: a named account's box
		// only ever ran on its token, whether or not the record says so.
		case s.accountToken || s.Account == account.BoxAccount:
			onToken[p] = true
		case agent: // a shell without the token says nothing
			offToken[p] = true
		}
		if !seen[p] {
			seen[p] = true
			pairs = append(pairs, p)
		}
	}
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	var out []BoxFile
	for _, p := range pairs {
		b, _, ok := boxread.ReadFile(boxHome(stateDir, p.box), rel, max)
		if !ok {
			continue
		}
		out = append(out, BoxFile{Box: p.box, Account: p.acct, AccountToken: onToken[p] && !offToken[p], Data: b})
	}
	return out
}
