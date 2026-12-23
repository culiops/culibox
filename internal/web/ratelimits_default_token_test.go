package web

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/session"
)

// quotaFixture is a server with a host quota file and box files a test can
// change between polls.
type quotaFixture struct {
	s     *Server
	host  string
	boxes []session.BoxFile
	now   int64
	reset int64
}

// newQuotaFixture has the default account on its own token.
func newQuotaFixture(t *testing.T) *quotaFixture {
	t.Helper()
	s, _, _ := acctServer(t)
	now := time.Now().Unix()
	f := &quotaFixture{s: s, host: filepath.Join(t.TempDir(), "host.json"), now: now, reset: now + 3600}
	s.RateLimitsFile = f.host
	s.BoxFiles = func(string, int64) []session.BoxFile { return f.boxes }
	if _, err := s.Accounts.SetDefaultToken(account.TokenID(account.Default)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *quotaFixture) writeHost(t *testing.T, age int64, used float64) {
	t.Helper()
	if err := os.WriteFile(f.host, boxRL(f.now-age, used, used, f.reset), 0o600); err != nil {
		t.Fatal(err)
	}
}

// box is one box's quota file, read age seconds ago.
func (f *quotaFixture) box(name string, onToken bool, age int64, used float64) session.BoxFile {
	return session.BoxFile{Box: name, Account: account.Default, AccountToken: onToken,
		Data: boxRL(f.now-age, used, used, f.reset)}
}

// def is the default account's quota: the top five-hour number, and every
// remembered five-hour one.
func (f *quotaFixture) def(t *testing.T) (top float64, seen []float64) {
	t.Helper()
	rl, ok := f.s.rateLimitsByAccount()[account.Default]
	if !ok || rl.FiveHour == nil {
		t.Fatalf("no default quota: %+v", rl)
	}
	if rl.Seen != nil {
		for _, r := range rl.Seen.FiveHour {
			seen = append(seen, r.UsedPercentage)
		}
	}
	slices.Sort(seen)
	return rl.FiveHour.UsedPercentage, seen
}

func (f *quotaFixture) want(t *testing.T, step string, top float64, seen ...float64) {
	t.Helper()
	gotTop, gotSeen := f.def(t)
	if gotTop != top || !slices.Equal(gotSeen, seen) {
		t.Fatalf("%s: top %v seen %v, want %v %v", step, gotTop, gotSeen, top, seen)
	}
}

// Host and boxes on the token are one quota: the newer reading wins either way,
// and what each side reported is remembered. Both share one window and name no
// model, so only the newest of the two stays in Seen.
func TestDefaultTokenQuotaFreshestWins(t *testing.T) {
	f := newQuotaFixture(t)
	f.writeHost(t, 60, 10)
	f.boxes = []session.BoxFile{f.box("box-a", true, 10, 30)}
	f.want(t, "box fresher", 30, 30)
	f.writeHost(t, 5, 40)
	f.want(t, "host fresher", 40, 40)
}

// Seen comes from both sources: readings of different windows both stay.
func TestDefaultTokenQuotaSeenFromBoth(t *testing.T) {
	f := newQuotaFixture(t)
	f.writeHost(t, 60, 10)
	b := f.box("box-a", true, 10, 30)
	b.Data = boxRL(f.now-10, 30, 30, f.reset+600)
	f.boxes = []session.BoxFile{b}
	f.want(t, "both", 30, 10, 30)
	// The box is gone: what it reported stays, the host file is shown.
	f.boxes = nil
	f.want(t, "box gone", 10, 10, 30)
}

// A box on a project's own secret is another identity: today's rule, it fills
// the gap only when there is nothing else.
func TestDefaultTokenQuotaProjectSecretBox(t *testing.T) {
	f := newQuotaFixture(t)
	f.writeHost(t, 60, 10)
	f.boxes = []session.BoxFile{f.box("box-own", false, 1, 90)}
	f.want(t, "host beats it", 10, 10)

	if err := os.Remove(f.host); err != nil {
		t.Fatal(err)
	}
	f.want(t, "alone", 90, 90)

	f.boxes = append(f.boxes, f.box("box-tok", true, 30, 20))
	f.want(t, "the token's box beats it", 20, 20)
}

// Replacing or removing the token forgets the pooled box readings and nothing
// else: not the host's file or readings, not a project-secret box's.
func TestDefaultTokenChangeKeepsHostReadings(t *testing.T) {
	for _, step := range []string{"replace", "remove"} {
		f := newQuotaFixture(t)
		f.writeHost(t, 60, 10)
		old := f.box("box-a", true, 30, 70)
		old.Data = boxRL(f.now-30, 70, 70, f.reset+600) // its own window, so it shows in Seen
		f.boxes = []session.BoxFile{old}
		f.want(t, step+": before", 70, 10, 70)

		if step == "remove" {
			if _, err := f.s.Accounts.SetDefaultToken(""); err != nil {
				t.Fatal(err)
			}
		}
		f.s.defaultTokenChanged()
		f.want(t, step+": after", 10, 10)
		if _, err := os.Stat(f.host); err != nil {
			t.Fatalf("%s: the host file: %v", step, err)
		}
	}
}

func TestDefaultTokenChangeCutoff(t *testing.T) {
	f := newQuotaFixture(t)
	f.boxes = []session.BoxFile{f.box("box-own", false, 30, 55), f.box("box-tok", true, 30, 70)}
	f.want(t, "before", 70, 70)
	f.s.defaultTokenChanged()
	// The old token's reading is ignored; the project's own box is not touched.
	f.want(t, "after", 55, 55)
	// The new token's readings count again.
	f.boxes[1] = f.box("box-tok", true, -5, 5)
	f.want(t, "new reading", 5, 5)
}

// The stored-value route changes default's token too.
func TestStoreValueChangedDefault(t *testing.T) {
	f := newQuotaFixture(t)
	f.writeHost(t, 60, 10)
	f.boxes = []session.BoxFile{f.box("box-a", true, 30, 70)}
	f.want(t, "before", 70, 70)
	f.s.storeValueChanged(account.TokenID(account.Default))
	f.want(t, "after", 10, 10)
}

// Without a token, default keeps today's rule whatever a box says about itself.
func TestDefaultQuotaWithoutToken(t *testing.T) {
	f := newQuotaFixture(t)
	if _, err := f.s.Accounts.SetDefaultToken(""); err != nil {
		t.Fatal(err)
	}
	f.writeHost(t, 60, 10)
	f.boxes = []session.BoxFile{f.box("box-a", true, 1, 90)}
	f.want(t, "host wins", 10, 10)
}

// On a combined install the claude-box folder is one more Host source, and a
// box session recorded on claude-box is the default account's.
func TestCombinedDefaultQuota(t *testing.T) {
	f := newQuotaFixture(t)
	if _, err := f.s.Accounts.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude,
		TokenSecret: account.TokenID(account.BoxAccount)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Accounts.RecordCombined(account.TokenID(account.BoxAccount)); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(f.s.Accounts.CombinedDir(), account.RateLimitsName)
	writeOld := func(age int64, used float64, reset int64) {
		if err := os.WriteFile(old, boxRL(f.now-age, used, used, reset), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.writeHost(t, 60, 10)
	writeOld(20, 25, f.reset+600)
	f.want(t, "the old folder is fresher", 25, 10, 25)
	f.writeHost(t, 5, 40)
	f.want(t, "the host file is fresher", 40, 25, 40)

	f.s.defaultTokenChanged()
	f.want(t, "a token change keeps both", 40, 25, 40)
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("the old folder's file: %v", err)
	}

	if err := os.Remove(f.host); err != nil {
		t.Fatal(err)
	}
	f.want(t, "only the old folder", 25, 25)

	b := f.box("box-a", true, -5, 80)
	b.Account = account.BoxAccount
	f.boxes = []session.BoxFile{b}
	m := f.s.rateLimitsByAccount()
	if _, ok := m[account.BoxAccount]; ok {
		t.Fatalf("claude-box has its own quota: %+v", m)
	}
	if top, _ := f.def(t); top != 80 {
		t.Fatalf("a claude-box box: default = %v, want 80", top)
	}
}
