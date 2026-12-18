package awsscope

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// allowListWhat names the allow-list policy for marshalPolicy, which gives it
// its own size error (allowSizeError) instead of the investigate wording.
const allowListWhat = "allow-list session policy"

// allowActionRe is one exact IAM action, "service:Action": no wildcard, no
// space, no policy variable. It is the same shape the app manifest accepts
// for a declared action (internal/apps/manifest actionRE), so what a manifest
// lets through is never refused here for its spelling.
var allowActionRe = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9]+$`)

// ValidAllowAction accepts one exact action for an allow-list: "service:Action"
// with no "*", "?", space or any other character. "*" and "service:*" are
// refused with the rest: an app that declares no exact action gets no policy.
func ValidAllowAction(a string) error {
	if !allowActionRe.MatchString(a) {
		return fmt.Errorf("allow-list action %q must be one exact action like ce:GetCostAndUsage (no * or ?, no spaces)", a)
	}
	return nil
}

// allowSizeError is an allow-list policy over STS's limit. AllowListPolicy
// fills actions so the text names what the app declared.
type allowSizeError struct {
	n       int
	actions []string
}

func (e *allowSizeError) Error() string {
	shown := e.actions
	more := ""
	if len(shown) > 8 {
		more = fmt.Sprintf(" and %d more", len(shown)-8)
		shown = shown[:8]
	}
	return fmt.Sprintf("the allow-list session policy for %d action(s) (%s%s) is %d characters; STS allows %d. It carries the project's own denies besides the actions, so declare fewer or shorter actions, or use fewer or shorter s3_read entries",
		len(e.actions), strings.Join(shown, ", "), more, e.n, MaxPolicyChars)
}

// AllowListPolicy is the session policy of an app code step: one Allow of
// exactly the declared actions on Resource "*", then the same Deny blocks the
// investigate scope's SessionPolicy emits (S3 objects outside s3Read, secret,
// parameter and DynamoDB item reads, KMS decryption other than through S3). An
// app never exceeds its project's fences: a declared action cannot reach what
// the project forbids (R1).
//
// Actions are checked one by one (ValidAllowAction), sorted and de-duplicated,
// so the same set always gives the same text. An empty list is refused. A
// policy over MaxPolicyChars is refused with a text that names the actions.
// The input slices are not changed.
func AllowListPolicy(partition string, actions, s3Read []string) (string, error) {
	if len(actions) == 0 {
		return "", errors.New("allow-list session policy: the app declares no action")
	}
	acts := slices.Clone(actions)
	for _, a := range acts {
		if err := ValidAllowAction(a); err != nil {
			return "", err
		}
	}
	slices.Sort(acts)
	acts = slices.Compact(acts)
	inv, err := investigateStatements(partition, s3Read)
	if err != nil {
		return "", err
	}
	// inv[0] is the investigate scope's Allow "*"; the Deny blocks follow.
	st := append([]statement{{Effect: "Allow", Action: acts, Resource: "*"}}, inv[1:]...)
	p, err := marshalPolicy(st, allowListWhat)
	var se *allowSizeError
	if errors.As(err, &se) {
		se.actions = acts
	}
	return p, err
}
