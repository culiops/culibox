package stepbox

import "github.com/culiops/culibox/internal/box"

// convBox is where an agent step's conversations folder (conv/) is mounted:
// Claude Code's projects folder in the box home, the session layout
// (box.ConversationsBox), so a run's conversation can later be opened as a
// session (F6). It lies inside HomeDir, so its mountpoint is made in the step
// home before docker runs.
const convBox = box.ConversationsBox
