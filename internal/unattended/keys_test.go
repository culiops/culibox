package unattended

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testID = "0a1b2c3d"

func sameCA(a, b *CA) bool { return a.key.Equal(b.key) && a.cert.Equal(b.cert) }

func TestKeychainTextRoundTrips(t *testing.T) {
	ca := newCA(t)
	text, err := encodeKeychain(ca)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[A-Z0-9-]+$`).MatchString(text) {
		t.Fatal("the Keychain text has a character that security(1) would need quoted")
	}
	// security -i reads a line into a buffer of 4096 bytes.
	if len(text) > 3000 {
		t.Fatalf("the Keychain text is %d characters", len(text))
	}
	got, err := decodeKeychain(text)
	if err != nil {
		t.Fatal(err)
	}
	if !sameCA(ca, got) {
		t.Fatal("the key that came back is another one")
	}
	other, _ := encodeKeychain(newCA(t))
	mixed := text[:strings.LastIndex(text, "-")] + other[strings.LastIndex(other, "-"):]
	for name, bad := range map[string]string{
		"empty": "", "cut": text[:len(text)-10], "no key": text[:strings.LastIndex(text, "-")],
		"another version": "CULIBOX9" + strings.TrimPrefix(text, "CULIBOX1"), "another key": mixed,
	} {
		if _, err := decodeKeychain(bad); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			noSecret(t, name, err.Error(), ca)
		}
	}
}

// fakeSecurity answers as security(1) does for the commands used.
type fakeSecurity struct {
	mu    sync.Mutex
	items map[string]string
	mute  bool // drops every write, still exits 0
	argv  []string
}

func (f *fakeSecurity) run(stdin string, args ...string) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.argv = append(f.argv, args...)
	if len(args) == 1 && args[0] == "-i" {
		args = strings.Fields(stdin)
	}
	opt := map[string]string{}
	for i := 1; i+1 < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			opt[args[i]] = args[i+1]
		}
	}
	name := opt["-s"] + "/" + opt["-a"]
	val, there := f.items[name]
	switch args[0] {
	case "add-generic-password":
		if there {
			return "", 45, nil
		}
		if !f.mute {
			f.items[name] = opt["-w"]
		}
		return "", 0, nil
	case "find-generic-password":
		if opt["-a"] == "" { // the first item of the service, and without -w its names
			for _, name := range sortedKeys(f.items) {
				if service, id, _ := strings.Cut(name, "/"); service == opt["-s"] {
					return "keychain: \"/Users/x/Library/Keychains/login.keychain-db\"\nversion: 512\nclass: \"genp\"\nattributes:\n" +
						"    0x00000007 <blob>=\"" + service + "\"\n    0x00000008 <blob>=<NULL>\n    \"acct\"<blob>=\"" + id + "\"\n" +
						"    \"desc\"<blob>=<NULL>\n    \"svce\"<blob>=\"" + service + "\"\n    \"type\"<uint32>=<NULL>\n", 0, nil
				}
			}
			return "", 44, nil
		}
		if !there {
			return "", 44, nil
		}
		return val + "\n", 0, nil
	case "delete-generic-password":
		if !there {
			return "", 44, nil
		}
		delete(f.items, name)
		return "", 0, nil
	}
	return "", 1, nil
}

func TestKeychainKeys(t *testing.T) {
	sec := &fakeSecurity{items: map[string]string{}}
	dir := t.TempDir()
	k := newKeychainKeys(dir, sec.run)
	ca := newCA(t)
	if _, err := k.Load(testID); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Load before Save: %v", err)
	}
	if err := k.Save(testID, ca); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Load(testID); err != nil || !sameCA(ca, got) {
		t.Fatalf("Load: %v", err)
	}
	if err := k.Save(testID, newCA(t)); err == nil {
		t.Error("a second Save replaced the key")
	}
	if got, err := k.Load(testID); err != nil || !sameCA(ca, got) {
		t.Errorf("the first key is gone: %v", err)
	}
	noSecret(t, "argv", strings.Join(sec.argv, " "), ca)
	if text, _ := encodeKeychain(ca); strings.Contains(strings.Join(sec.argv, " "), text) {
		t.Error("the key was passed as an argument, where every process can read it")
	}
	if _, err := newKeychainKeys(t.TempDir(), sec.run).Load(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("another data folder sees the key: %v", err)
	}
	if id, err := k.Any(); id != testID || err != nil {
		t.Errorf("Any = %q, %v", id, err)
	}
	if id, err := newKeychainKeys(t.TempDir(), sec.run).Any(); id != "" || !errors.Is(err, ErrNoKey) {
		t.Errorf("another data folder lists the key: %q, %v", id, err)
	}
	if err := k.Delete(testID); err != nil {
		t.Fatal(err)
	}
	if id, err := k.Any(); id != "" || !errors.Is(err, ErrNoKey) {
		t.Errorf("deleted, and Any = %q, %v", id, err)
	}
	if len(sec.items) != 0 {
		t.Error("Delete left the item")
	}
	// The item of a data folder that has moved has another name, so "not
	// found" must never read as "gone".
	if err := k.Delete(testID); !errors.Is(err, ErrNoKey) {
		t.Errorf("deleting what was not found: %v, want ErrNoKey", err)
	}
}

// Another CuliBox process can add the item between the look and the write.
func TestKeychainSaveLosesToAnotherSave(t *testing.T) {
	sec := &fakeSecurity{items: map[string]string{}}
	dir, first, second := t.TempDir(), newCA(t), newCA(t)
	raced := false
	k := newKeychainKeys(dir, func(stdin string, args ...string) (string, int, error) {
		if args[0] == "-i" && !raced {
			raced = true
			if err := newKeychainKeys(dir, sec.run).Save(testID, first); err != nil {
				t.Error(err)
			}
		}
		return sec.run(stdin, args...)
	})
	if err := k.Save(testID, second); !errors.Is(err, errKeyExists) {
		t.Errorf("the second Save = %v, want %v", err, errKeyExists)
	}
	if got, err := k.Load(testID); err != nil || !sameCA(got, first) {
		t.Errorf("the first key was replaced: %v", err)
	}
}

// saveAtOnce saves many keys under one id at the same moment, and wants one
// success, the others told that a key exists, and the winner's key kept.
func saveAtOnce(t *testing.T, k Keys) {
	t.Helper()
	const n = 8
	cas, errs := make([]*CA, n), make([]error, n)
	for i := range cas {
		cas[i] = newCA(t)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range cas {
		wg.Go(func() {
			<-start
			errs[i] = k.Save(testID, cas[i])
		})
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Fatalf("saves %d and %d both succeeded", winner, i)
		case !errors.Is(err, errKeyExists):
			t.Errorf("save %d: %v, want %v", i, err, errKeyExists)
		}
	}
	if winner < 0 {
		t.Fatal("no save succeeded")
	}
	if got, err := k.Load(testID); err != nil || !sameCA(got, cas[winner]) {
		t.Fatalf("the key that is kept is not the winner's (%v)", err)
	}
}

func TestKeychainSavesAtOnce(t *testing.T) {
	for range 20 {
		saveAtOnce(t, newKeychainKeys(t.TempDir(), (&fakeSecurity{items: map[string]string{}}).run))
	}
}

func TestKeychainFailuresAreErrors(t *testing.T) {
	ca := newCA(t)
	k := newKeychainKeys(t.TempDir(), (&fakeSecurity{items: map[string]string{}, mute: true}).run)
	if err := k.Save(testID, ca); err == nil {
		t.Error("a write that was not kept was reported as saved")
	}
	for name, run := range map[string]securityRun{
		"locked":  func(string, ...string) (string, int, error) { return "", 36, nil },
		"slow":    securityAt("/bin/sleep", 50*time.Millisecond).asleep,
		"missing": func(string, ...string) (string, int, error) { return "", -1, errors.New("no such program") },
		"strange": func(_ string, args ...string) (string, int, error) {
			if slices.Contains(args, "-a") {
				return "", 1, nil
			}
			return "attributes:\n    \"acct\"<blob>=0x0A\n", 0, nil
		},
	} {
		k := newKeychainKeys(t.TempDir(), run)
		if err := k.Save(testID, ca); err == nil {
			t.Errorf("%s: Save succeeded", name)
		}
		if _, err := k.Load(testID); err == nil || errors.Is(err, ErrNoKey) {
			t.Errorf("%s: Load = %v; an unreadable Keychain is not a missing key", name, err)
		}
		err := k.Delete(testID)
		if err == nil {
			t.Errorf("%s: Delete succeeded", name)
		}
		if name == "locked" || name == "slow" {
			_, lerr := k.Load(testID)
			_, aerr := k.Any()
			for op, err := range map[string]error{"Save": k.Save(testID, ca), "Load": lerr, "Delete": err, "Any": aerr} {
				if !strings.Contains(err.Error(), "Keychain Access") {
					t.Errorf("%s: %s does not say where to unlock it: %v", name, op, err)
				}
			}
		}
		if _, err := k.Any(); err == nil || errors.Is(err, ErrNoKey) {
			t.Errorf("%s: Any = %v", name, err)
		}
	}
}

// asleep is a security(1) that waits for a person who is not there.
func (r securityRun) asleep(string, ...string) (string, int, error) { return r("", "30") }

func TestSecurityHasATimeLimit(t *testing.T) {
	begin := time.Now()
	_, exit, err := securityAt("/bin/sleep", 50*time.Millisecond).asleep("")
	if !errors.Is(err, errKeychainSlow) || exit == 0 {
		t.Errorf("exit %d, %v", exit, err)
	}
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("it took %s", took)
	}
	out, exit, err := securityAt("/bin/cat", time.Minute)("the text")
	if out != "the text" || exit != 0 || err != nil {
		t.Errorf("%q, %d, %v", out, exit, err)
	}
	if out, exit, err = securityAt("/bin/cat", time.Minute)("", "/no/such/file"); out != "" || exit <= 0 || err != nil {
		t.Errorf("%q, %d, %v", out, exit, err)
	}
	if _, _, err = securityAt("/no/such/program", time.Minute)(""); err == nil || errors.Is(err, errKeychainSlow) {
		t.Errorf("%v", err)
	}
}

func TestKeyIDs(t *testing.T) {
	ca := newCA(t)
	stores := map[string]Keys{
		"file":     NewFileKeys(t.TempDir()),
		"keychain": newKeychainKeys(t.TempDir(), (&fakeSecurity{items: map[string]string{}}).run),
	}
	for name, k := range stores {
		for _, id := range []string{"", ".", "..", "../../x", "0a1b2c3", "0a1b2c3d4", "0A1B2C3D", "0a1b2c3g", "0a1b2c3d\n", "0a1b2c -"} {
			_, lerr := k.Load(id)
			for op, err := range map[string]error{"Save": k.Save(id, ca), "Load": lerr, "Delete": k.Delete(id)} {
				if err == nil || errors.Is(err, ErrNoKey) {
					t.Errorf("%s: %s(%q) = %v", name, op, id, err)
				}
			}
		}
		if err := k.Save(testID, nil); err == nil {
			t.Errorf("%s: Save(nil) succeeded", name)
		}
	}
}

// noSecret fails when text holds the key of ca in any spelling fmt could give.
func noSecret(t *testing.T, where, text string, ca *CA) {
	t.Helper()
	noKey(t, where, text, ca.key)
}

func TestNothingPrintsAKey(t *testing.T) {
	ca := newCA(t)
	leaf := newLeaf(t, ca, "demo", t0)
	s := Session{AccessKeyID: "FAKEID", SecretAccessKey: NewSecret("the-secret-part"), SessionToken: NewSecret("the-token-part"), RoleARN: "arn:x", Serial: "ab", Expires: t0}
	in := SessionInput{Region: "eu-west-1", Leaf: leaf}
	values := []any{ca, *ca, leaf, &leaf, in, &in, s, &s, Client{}, &Client{}, NewFileKeys(t.TempDir()), newKeychainKeys(t.TempDir(), (&fakeSecurity{}).run),
		struct{ C *CA }{ca}, struct{ L Leaf }{leaf}, struct{ l Leaf }{leaf}, struct{ c CA }{*ca}, struct{ s Session }{s}, struct{ s *Session }{&s},
		s.SecretAccessKey, struct{ s Secret }{s.SessionToken}, []Session{s}, map[string]Leaf{"a": leaf}}
	for _, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%p", "%w", "%c", "%U", "%t"} {
			text := fmt.Sprintf(verb, v) + fmt.Errorf(verb, v).Error()
			where := fmt.Sprintf("%T with %s", v, verb)
			noKey(t, where, text, ca.key)
			noKey(t, where, text, leaf.key)
			for _, part := range []string{"the-secret-part", "the-token-part", fmt.Sprintf("%x", "the-secret-part"), fmt.Sprintf("%x", "the-token-part")} {
				if strings.Contains(text, part) {
					t.Errorf("%s prints a credential", where)
				}
			}
		}
		noJSONSecret(t, v)
	}
	if s.SecretAccessKey.Reveal() != "the-secret-part" || (Secret{}).Reveal() != "" {
		t.Error("Reveal does not give the secret back")
	}
	if !strings.Contains(ca.String(), "CuliBox") || !strings.Contains(leaf.String(), "culibox-app-demo") || !strings.Contains(s.String(), "arn:x") {
		t.Errorf("String() says too little: %s, %s, %s", ca, leaf, s)
	}
}
