package launcher

import "regexp"

var claudeVersionRe = regexp.MustCompile(`(?m)^([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}) \(Claude Code\)\r?$`)

// claudeVersion is the release in what `claude --version` printed, "" for the answer
// of any other program (a shim that speaks for itself has a version too).
func claudeVersion(out []byte) string {
	if m := claudeVersionRe.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return ""
}
