package rafake

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const (
	servicePrincipal = "rolesanywhere.amazonaws.com"
	keyCN            = "aws:PrincipalTag/x509Subject/CN"
	keySourceARN     = "aws:SourceArn"
)

// roleActions are what a role must allow the service before a session can be
// made: to open it, to tag it with the certificate's fields, and to name who
// opened it.
var roleActions = []string{"sts:AssumeRole", "sts:TagSession", "sts:SetSourceIdentity"}

// TrustPolicy is a role's trust policy as it should be: the service, its three
// actions, one certificate name and one anchor.
func TrustPolicy(cn, anchorARN string) string {
	b, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect":    "Allow",
			"Principal": map[string]string{"Service": servicePrincipal},
			"Action":    roleActions,
			"Condition": map[string]any{
				"StringEquals": map[string]string{keyCN: cn},
				"ArnEquals":    map[string]string{keySourceARN: anchorARN},
			},
		}},
	})
	return string(b)
}

// allows reads a trust policy and says why a certificate with this name, from
// this anchor, cannot open the role; nil means it can. It knows only the parts
// of the policy language that such a policy needs. Anything else is an error,
// never skipped: a condition that is not understood would otherwise look like
// one that holds. A role without a condition opens, as it does in AWS.
func allows(policy, cn, anchorARN string) error {
	statements, err := readPolicy(policy)
	if err != nil {
		return fmt.Errorf("the role's trust policy is not understood: %w", err)
	}
	have := map[string]string{keyCN: cn, keySourceARN: anchorARN}
	open := map[string]bool{}
	for _, st := range statements {
		holds := slices.Contains(st.services, servicePrincipal)
		for _, c := range st.conditions {
			holds = holds && slices.Contains(c.values, have[c.key])
		}
		for _, a := range st.actions {
			open[a] = open[a] || holds
		}
	}
	for _, a := range roleActions {
		if !open[a] {
			return fmt.Errorf("the role's trust policy does not allow %s for this certificate and anchor", a)
		}
	}
	return nil
}

type statement struct {
	services, actions []string
	conditions        []condition
}

type condition struct {
	key    string
	values []string
}

func readPolicy(text string) ([]statement, error) {
	top, err := object([]byte(text), "Version", "Id", "Statement")
	if err != nil {
		return nil, err
	}
	if v, err := list(top["Version"]); err != nil || len(v) != 1 || v[0] != "2012-10-17" {
		return nil, errors.New("Version must be 2012-10-17")
	}
	var raw []json.RawMessage
	if json.Unmarshal(top["Statement"], &raw) != nil {
		raw = []json.RawMessage{top["Statement"]} // one statement may stand alone
	}
	var out []statement
	for _, r := range raw {
		st, err := readStatement(r)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func readStatement(raw json.RawMessage) (st statement, err error) {
	el, err := object(raw, "Sid", "Effect", "Principal", "Action", "Condition")
	if err != nil {
		return st, err
	}
	if effect, err := list(el["Effect"]); err != nil || len(effect) != 1 || effect[0] != "Allow" {
		return st, errors.New("Effect must be Allow")
	}
	principal, err := object(el["Principal"], "Service")
	if err != nil {
		return st, fmt.Errorf("Principal: %w", err)
	}
	if st.services, err = list(principal["Service"]); err != nil {
		return st, fmt.Errorf("Principal: %w", err)
	}
	if st.actions, err = list(el["Action"]); err != nil {
		return st, fmt.Errorf("Action: %w", err)
	}
	for _, a := range st.actions {
		if !slices.Contains(roleActions, a) {
			return st, fmt.Errorf("unknown action %q", a)
		}
	}
	if el["Condition"] == nil {
		return st, nil
	}
	operators, err := object(el["Condition"], "StringEquals", "ArnEquals")
	if err != nil {
		return st, fmt.Errorf("Condition: %w", err)
	}
	for op, raw := range operators {
		known := []string{keySourceARN}
		if op == "StringEquals" {
			known = append(known, keyCN)
		}
		keys, err := object(raw, known...)
		if err != nil {
			return st, fmt.Errorf("%s: %w", op, err)
		}
		if len(keys) == 0 {
			return st, fmt.Errorf("%s is empty", op)
		}
		for key, raw := range keys {
			values, err := list(raw)
			if err != nil {
				return st, fmt.Errorf("%s: %w", key, err)
			}
			for _, v := range values {
				// ArnEquals matches wildcards, and both know variables.
				if strings.ContainsAny(v, "*?$") {
					return st, fmt.Errorf("%s: %q is a pattern, not an exact value", key, v)
				}
			}
			st.conditions = append(st.conditions, condition{key, values})
		}
	}
	return st, nil
}

// object reads one JSON object, refusing a name that is not known, is spelled
// in another case, or comes twice; encoding/json would let all three pass.
func object(raw []byte, known ...string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("an object is missing")
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, errors.New("malformed JSON")
		}
		name, _ := t.(string)
		if !slices.Contains(known, name) {
			return nil, fmt.Errorf("unknown element %q", name)
		}
		if _, twice := out[name]; twice {
			return nil, fmt.Errorf("%s is there twice", name)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, errors.New("malformed JSON")
		}
		out[name] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("malformed JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows the object")
	}
	return out, nil
}

// list reads a text or a list of texts; IAM takes either. None is an error.
func list(raw json.RawMessage) ([]string, error) {
	var one *string
	if json.Unmarshal(raw, &one) == nil && one != nil {
		return []string{*one}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil || len(many) == 0 {
		return nil, errors.New("a text or a list of texts is missing")
	}
	return many, nil
}
