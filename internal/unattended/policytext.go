package unattended

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
)

// readPolicy reads a policy as IAM returns it, URL-encoded or plain. A name that
// comes twice in one object, also in another case, is an error: the two could be
// read differently here and in AWS.
func readPolicy(text string) (map[string]any, error) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") {
		plain, err := url.PathUnescape(text)
		if err != nil {
			return nil, errors.New("the policy is not JSON")
		}
		text = plain
	}
	dec := json.NewDecoder(strings.NewReader(text))
	v, err := readJSON(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows the policy")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("the policy is not an object")
	}
	return m, nil
}

func readJSON(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, errors.New("the policy is malformed")
	}
	switch t {
	case json.Delim('{'):
		out, seen := map[string]any{}, map[string]bool{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return nil, errors.New("the policy is malformed")
			}
			name, _ := t.(string)
			if seen[strings.ToLower(name)] {
				return nil, fmt.Errorf("%q is in the policy twice", name)
			}
			seen[strings.ToLower(name)] = true
			if out[name], err = readJSON(dec); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = dec.Token()
		return out, err
	}
	return t, nil
}

// canonical is a policy in one spelling: AWS may give a list of one as a text,
// and any order. Nothing else is evened out, so what is left to differ differs.
func canonical(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			switch _, text := e.(string); {
			case text && !slices.Contains([]string{"Version", "Id", "Sid", "Effect"}, k):
				e = []any{e}
			case k == "Statement":
				if _, one := e.(map[string]any); one {
					e = []any{e}
				}
			}
			out[k] = canonical(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		texts := true
		for i, e := range v {
			_, isText := e.(string)
			texts = texts && isText
			out[i] = canonical(e)
		}
		if texts {
			slices.SortFunc(out, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
			out = slices.Compact(out)
		}
		return out
	}
	return v
}

func samePolicy(got, want map[string]any) bool {
	a, errA := json.Marshal(canonical(got))
	b, errB := json.Marshal(canonical(want))
	return errA == nil && errB == nil && string(a) == string(b)
}

// trustIs reports whether a role's trust policy is the file's: one statement,
// for certificates of this anchor made out to this app.
func trustIs(text, anchorARN, app string) bool {
	got, err := readPolicy(text)
	if err != nil {
		return false
	}
	want, err := readPolicy(roleTrustJSON(anchorARN, app))
	return err == nil && samePolicy(got, want)
}

// readsAre reports whether a role's policy is the file's: one statement that
// allows exactly these actions. The file's only_from may narrow it to addresses,
// which are from.
func readsAre(text string, actions []string) (from []string, same bool) {
	got, err := readPolicy(text)
	if err != nil {
		return nil, false
	}
	want, err := readPolicy(tfJSON([]tfStatement{{Effect: "Allow", Action: actions, Resource: "*"}}))
	if err != nil {
		return nil, false
	}
	if list, ok := canonical(got).(map[string]any)["Statement"].([]any); ok && len(list) == 1 {
		if st, ok := list[0].(map[string]any); ok {
			if from = onlyFrom(st["Condition"]); from != nil {
				delete(st, "Condition")
				got["Statement"] = st
			}
		}
	}
	return from, samePolicy(got, want)
}

// onlyFrom is the addresses of a condition (canonical) that only_from makes; nil
// for any other.
func onlyFrom(cond any) []string {
	op, _ := cond.(map[string]any)
	key, _ := op["IpAddress"].(map[string]any)
	list, _ := key["aws:SourceIp"].([]any)
	if len(op) != 1 || len(key) != 1 {
		return nil
	}
	var from []string
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil
		}
		from = append(from, printable(s))
	}
	return from
}

// openTo says why a certificate of our anchor could open a role with this trust
// policy, if a profile lists it: "" means it cannot. It errs on the side of a
// reason: a policy or a principal it does not understand is one.
//
// A role is closed to us when it does not accept Roles Anywhere at all, or when
// every statement that does is pinned: aws:SourceArn names exact trust anchors,
// and passes ("" = our certificate does not) has nothing against any of them.
// Nothing else is a pin. aws:SourceAccount is no pin because
// our anchor is in the same account; a subject or issuer name is none because
// whoever holds our key chooses it; a pattern and an IfExists let others pass.
func openTo(trust string, passes func(anchorARN string) string) string {
	doc, err := readPolicy(trust)
	if err != nil {
		return "its trust policy cannot be read"
	}
	list, ok := field(canonical(doc), "Statement").([]any)
	if !ok {
		return "its trust policy cannot be read"
	}
	for _, st := range list {
		if effect, _ := field(st, "Effect").(string); effect == "Deny" {
			continue
		}
		if !acceptsAnywhere(st) {
			continue
		}
		anchors, pinned := pin(field(st, "Condition"))
		if !pinned {
			return "it accepts certificates of any trust anchor in the account"
		}
		for _, arn := range anchors {
			if why := passes(arn); why != "" {
				return why
			}
		}
	}
	return ""
}

// field is a member of an object by name in any case, nil when there is none.
func field(v any, name string) any {
	m, _ := v.(map[string]any)
	for k, e := range m {
		if strings.EqualFold(k, name) {
			return e
		}
	}
	return nil
}

// acceptsAnywhere reports whether a statement's principal can be the Roles
// Anywhere service.
func acceptsAnywhere(st any) bool {
	who := field(st, "Principal")
	if who == nil { // NotPrincipal, or nothing that is understood
		return true
	}
	if m, ok := who.(map[string]any); ok {
		for kind, e := range m {
			names, ok := e.([]any)
			if !ok {
				return true
			}
			for _, n := range names {
				s, ok := n.(string)
				s = strings.ToLower(s)
				if !ok || s == "*" || strings.EqualFold(kind, "Service") && (strings.HasPrefix(s, "rolesanywhere") || strings.ContainsAny(s, "*?")) {
					return true
				}
			}
		}
		return false
	}
	return true // "*", or a form that is not known
}

// pin reads a statement's condition. It is pinned when an operator that needs
// the key to be there compares aws:SourceArn with exact trust anchor ARNs.
// anchors are those that pass every such comparison.
func pin(cond any) (anchors []string, pinned bool) {
	ops, _ := cond.(map[string]any)
	for op, keys := range ops {
		if !slices.Contains([]string{"stringequals", "stringlike", "arnequals", "arnlike"}, strings.ToLower(op)) {
			continue
		}
		values, _ := field(keys, "aws:SourceArn").([]any)
		var exact []string
		for _, v := range values {
			s, _ := v.(string)
			if m := rolesAnywhereRE.FindStringSubmatch(s); m != nil && m[4] == "trust-anchor" {
				exact = append(exact, s)
			}
		}
		if len(exact) == 0 || len(exact) != len(values) {
			continue
		}
		if !pinned {
			anchors, pinned = exact, true
			continue
		}
		anchors = slices.DeleteFunc(anchors, func(a string) bool { return !slices.Contains(exact, a) })
	}
	return anchors, pinned
}
