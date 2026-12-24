package runner

import (
	"strconv"
	"strings"
)

// SignedOutConnections are the AWS connections a step's or a run's reason says
// were signed out (signedOutReason); nil when it says something else. ClassAuth
// alone does not tell: a signed-out agent account ends a run with it too.
func SignedOutConnections(reason string) []string {
	_, rest, ok := strings.Cut(reason, "the AWS sign-in of connection ")
	if !ok {
		return nil
	}
	var out []string
	for {
		q, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return nil
		}
		name, err := strconv.Unquote(q)
		if err != nil {
			return nil
		}
		out = append(out, name)
		if rest, ok = strings.CutPrefix(rest[len(q):], ", "); !ok {
			return out
		}
	}
}
