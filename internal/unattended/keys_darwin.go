package unattended

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
)

// Absolute, so a PATH entry cannot stand in for it.
const securityBin = "/usr/bin/security"

// NewKeys keeps the keys of this data folder in the login Keychain.
func NewKeys(dataDir string) Keys { return newKeychainKeys(dataDir, runSecurity) }

func runSecurity(stdin string, args ...string) (string, int, error) {
	var out bytes.Buffer
	cmd := exec.Command(securityBin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &out
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return "", ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return out.String(), 0, nil
}
