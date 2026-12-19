package stepbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/box"
)

// convBox is where an agent step's conversations folder (conv/) is mounted:
// Claude Code's projects folder in the box home, the session layout
// (box.ConversationsBox), so a run's conversation can later be opened as a
// session (F6). It lies inside HomeDir, so its mountpoint is made in the step
// home before docker runs.
const convBox = box.ConversationsBox

// claudeEnv are the env names a Claude agent step gets (D17, H1): the
// account's token and the switch that keeps Claude Code to its API host.
var claudeEnv = []string{account.TokenEnv, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"}

// writeHomeState writes the first-run state of Claude Code into the home.
func (f *Folder) writeHomeState() error {
	body, err := json.Marshal(map[string]any{
		"hasCompletedOnboarding": true,
		"theme":                  "dark",
		"projects":               map[string]any{Workdir: map[string]any{"hasTrustDialogAccepted": true}},
	})
	if err != nil {
		return err
	}
	home, err := state.OpenStepRoot(f.base, filepath.Join(f.rel, "home"))
	if err != nil {
		return err
	}
	defer home.Close()
	out, err := home.OpenFile(".claude.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("stepbox: seeding the agent state: %w", err)
	}
	if _, err := out.Write(append(body, '\n')); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
