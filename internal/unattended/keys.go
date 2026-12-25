package unattended

import (
	"bytes"
	"context"
	"encoding/base32"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/secretstore"
)

// Keys keeps the authority's key of each connection that runs without a
// sign-in. It sits outside the encrypted store on purpose: the store locks
// itself, and these runs happen when nobody is there to unlock it. Any program
// that runs as the same user can read it, on Linux and on macOS alike.
type Keys interface {
	// Save keeps a new key. It never replaces one that is there: of several
	// saves under one id, at most one succeeds, and its key is the one kept.
	Save(id string, ca *CA) error
	// Load returns ErrNoKey when nothing is kept under id. Any other error
	// means there may be a key that could not be read safely.
	Load(id string) (*CA, error)
	// Delete removes the key; nil means it was here and is gone. ErrNoKey means
	// it was not found here, which does not say that it is gone: on macOS the
	// item's name follows from the data folder's path, so after that folder has
	// moved the old item is still in the Keychain, where nothing looks for it.
	// After any error, ErrNoKey too, only disabling the trust anchor in AWS
	// makes sure that the key opens nothing, and the caller must say so.
	Delete(id string) error
	// Any is the id of a key that is kept for this data folder, ErrNoKey when
	// there is none. It is for a key whose folder is gone, so that nothing else
	// names it, and never reads the key itself. It gives one of several, always
	// the same: another one shows once that is deleted.
	Any() (id string, err error)
}

// ErrNoKey says that no key was found under this id for this data folder.
var ErrNoKey = errors.New("there is no key for this connection")

var errKeyExists = errors.New("there is a key for this connection already; delete it first")

var idRE = regexp.MustCompile(`^[0-9a-f]{8}$`)

func checkID(id string) error {
	if !idRE.MatchString(id) {
		return fmt.Errorf("%q is not the id of a key (8 hex digits)", id)
	}
	return nil
}

// The Keychain is reached through security(1), whose stdin is a command line of
// at most 4096 bytes. PEM would need quoting there, so the certificate and the
// key are written in base32, which is A-Z and 2-7, with "-" between the parts.
const keychainVersion = "CULIBOX1"

var keychainText = base32.StdEncoding.WithPadding(base32.NoPadding)

func encodeKeychain(ca *CA) (string, error) {
	key, err := ca.keyDER()
	if err != nil {
		return "", err
	}
	return keychainVersion + "-" + keychainText.EncodeToString(ca.cert.Raw) + "-" + keychainText.EncodeToString(key), nil
}

func decodeKeychain(s string) (*CA, error) {
	malformed := errors.New("the key in the Keychain is malformed")
	part := strings.Split(s, "-")
	if len(part) != 3 || part[0] != keychainVersion {
		return nil, malformed
	}
	cert, err := keychainText.DecodeString(part[1])
	if err != nil {
		return nil, malformed
	}
	key, err := keychainText.DecodeString(part[2])
	if err != nil {
		return nil, malformed
	}
	return parseCA(cert, key)
}

// securityRun runs security(1) with args and stdin. err means it never ran.
type securityRun func(stdin string, args ...string) (stdout string, exit int, err error)

// security(1) exits with this when the item is not there.
const keychainNotFound = 44

// securityTime is how long one call of security(1) may take. It waits while macOS
// asks for a password, and the weekly check and the apps' steps have nobody there
// to answer.
const securityTime = 30 * time.Second

var errKeychainSlow = errors.New("the macOS Keychain did not answer in time")

// securityAt runs the program at bin for at most limit. It is built on every
// platform for the tests.
func securityAt(bin string, limit time.Duration) securityRun {
	return func(stdin string, args ...string) (string, int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		var out bytes.Buffer
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Stdout = &out
		cmd.WaitDelay = time.Second // for whatever still holds its output
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return out.String(), 0, nil
		case ctx.Err() != nil:
			return "", -1, errKeychainSlow
		case errors.As(err, &ee):
			return "", ee.ExitCode(), nil
		}
		return "", -1, err
	}
}

// keychainKeys keeps the keys in the login Keychain. It is built on every
// platform so that it can be tested on every platform; only macOS uses it.
type keychainKeys struct {
	// service is the item's name. It holds the data folder's hash, so two
	// CuliBox instances of one user never share a key.
	service string
	run     securityRun
}

func newKeychainKeys(dataDir string, run securityRun) keychainKeys {
	return keychainKeys{service: "culibox-unattended-" + secretstore.KeyHash(dataDir), run: run}
}

func (k keychainKeys) Save(id string, ca *CA) error {
	if err := checkID(id); err != nil {
		return err
	}
	text, err := encodeKeychain(ca)
	if err != nil {
		return err
	}
	if _, err := k.find(id); err == nil {
		return errKeyExists
	} else if !errors.Is(err, ErrNoKey) {
		return err
	}
	// On stdin, never as an argument, which every process can read. The exit
	// status of "security -i" says little, so what counts is what comes back.
	_, _, runErr := k.run(fmt.Sprintf("add-generic-password -s %s -a %s -w %s\n", k.service, id, text), "-i")
	got, err := k.find(id)
	if runErr == nil && err == nil && got != text {
		// Another save came in between. Without -U security(1) does not
		// replace an item, so that one's key is untouched.
		return errKeyExists
	}
	if runErr != nil || err != nil {
		return errors.New("the macOS Keychain did not keep the key: " + unlockKeychain)
	}
	return nil
}

func (k keychainKeys) Load(id string) (*CA, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	text, err := k.find(id)
	if err != nil {
		return nil, err
	}
	return decodeKeychain(text)
}

func (k keychainKeys) find(id string) (string, error) {
	out, exit, err := k.run("", "find-generic-password", "-s", k.service, "-a", id, "-w")
	switch {
	case err == nil && exit == 0:
		return strings.TrimSpace(out), nil
	case err == nil && exit == keychainNotFound:
		return "", ErrNoKey
	}
	return "", keychainError("read", exit, err)
}

// keychainAccount is the line of an item's id in what security(1) prints.
var keychainAccount = regexp.MustCompile(`(?m)^\s*"acct"<blob>="([0-9a-f]{8})"\s*$`)

// Any asks for an item by its service alone. Without -w and -g security(1)
// prints the names of the item and not what it holds, so macOS asks nobody. It
// can only give the first one: a list of all would be of every password that the
// user has (dump-keychain), which is none of CuliBox's business.
func (k keychainKeys) Any() (string, error) {
	out, exit, err := k.run("", "find-generic-password", "-s", k.service)
	switch {
	case err == nil && exit == keychainNotFound:
		return "", ErrNoKey
	case err != nil || exit != 0:
		return "", keychainError("looked for", exit, err)
	}
	m := keychainAccount.FindStringSubmatch(out)
	if m == nil {
		return "", errors.New("the macOS Keychain has a key of CuliBox, and what it says about it cannot be read")
	}
	return m[1], nil
}

func (k keychainKeys) Delete(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	_, exit, err := k.run("", "delete-generic-password", "-s", k.service, "-a", id)
	switch {
	case err == nil && exit == 0:
		return nil
	case err == nil && exit == keychainNotFound:
		return ErrNoKey
	}
	return keychainError("deleted", exit, err)
}

const unlockKeychain = "open the app Keychain Access, unlock the keychain \"login\", and click Allow if macOS asks, then try again"

func keychainError(what string, exit int, err error) error {
	if errors.Is(err, errKeychainSlow) {
		return fmt.Errorf("the key could not be %s: %w. It may be waiting for your password: %s", what, err, unlockKeychain)
	}
	if err != nil {
		return fmt.Errorf("the key could not be %s: could not run security: %w", what, err)
	}
	return fmt.Errorf("the key could not be %s from the macOS Keychain (security exited %d): %s", what, exit, unlockKeychain)
}
