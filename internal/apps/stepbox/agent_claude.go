package stepbox

import (
	"github.com/culiops/culibox/internal/account"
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
