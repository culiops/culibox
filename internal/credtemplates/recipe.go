package credtemplates

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// BuildRecipe makes the one token entry a token recipe describes, from the
// user's answers. It is the one builder behind the Credentials tiles built from
// a shipped recipe and behind a Library entry's own form. provider and
// providerLabel come from the entry (the recipe holds neither); template is the
// id recorded on the token (the tile's id, or "" when no tile derives from the
// entry). An empty label becomes providerLabel. Like Build it does not run
// StaticToken.Validate: there is no value yet, and the credential manager runs
// it.
//
// A refusal reads "<Name>: <reason>" and is a *config.FieldError whose Path is
// the field's key, so a caller can show it next to the field. A field that the
// chosen option does not need is not read, and an answer for it is ignored, as
// the tiles always did.
func BuildRecipe(r config.TokenRecipe, provider, providerLabel, template, name, label string, prod bool, fields map[string]string) ([]config.StaticToken, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	for k := range fields {
		if !knownAnswer(r, k) {
			return nil, fmt.Errorf("no field %q", k)
		}
	}
	e := config.StaticToken{Name: name, Provider: provider, Template: template, Label: label, Prod: prod,
		Env: slices.Clone(r.Value.Env)}
	if e.Label == "" {
		e.Label = providerLabel
	}

	// With kinds the kind is read first: it decides the secret's variables, the
	// hosts and the config rows. It is saved as "" for the first kind.
	var kind *config.RecipeKind
	if len(r.Kinds) > 0 {
		id := strings.TrimSpace(fields[config.RecipeKindKey])
		i := slices.IndexFunc(r.Kinds, func(k config.RecipeKind) bool { return k.ID == id })
		switch {
		case id == "" || id == config.RecipeKindDetect:
			return nil, refuseKey(config.RecipeKindKey, "token kind", errors.New("choose which kind of token this is"))
		case i < 0:
			return nil, refuseKey(config.RecipeKindKey, "token kind", errors.New("choose one of the listed kinds"))
		}
		kind = &r.Kinds[i]
		e.Env = slices.Clone(kind.Env)
		if i > 0 {
			e.Kind = kind.ID
		}
	}
	// The normalised answer of each field, by key, for a kind's config rows.
	values := map[string]string{}
	hosts := map[string]config.TokenEgress{}

	// The select is read first (it is asked for first and decides what else is
	// asked for), then the fields in form order.
	var chosen *config.RecipeOption
	if sel := r.Select(); sel != nil {
		v := fields[sel.Key]
		i := slices.IndexFunc(sel.Options, func(o config.RecipeOption) bool { return o.Value == v })
		if i < 0 {
			return nil, refuse(sel, errors.New("choose one of the listed options"))
		}
		chosen = &sel.Options[i]
		for _, h := range chosen.Hosts {
			e.Egress = append(e.Egress, config.TokenEgress{Host: h})
		}
	}
	for _, f := range r.Fields {
		if f.Kind == config.RecipeSelect {
			continue
		}
		if when := r.When(f.Key); when != nil && (chosen == nil || !slices.Contains(chosen.Needs, f.Key)) {
			continue
		}
		val := fields[f.Key]
		switch f.Kind {
		case config.RecipeURL:
			h, port, base, err := httpsBase(val)
			if err != nil {
				return nil, refuse(&f, err)
			}
			if f.Plain && (port != 0 || base != "https://"+h) {
				return nil, refuse(&f, errors.New(plainReason(f.Label)))
			}
			if f.Hosts {
				e.Egress = append(e.Egress, config.TokenEgress{Host: h, Port: port})
			}
			values[f.Key], hosts[f.Key] = base, config.TokenEgress{Host: h, Port: port}
			for _, c := range f.Config {
				setConfig(&e, c.Env, base+c.Suffix)
			}
		case config.RecipeEmail:
			v, err := singleLineEmail(val)
			if err != nil {
				return nil, refuse(&f, err)
			}
			values[f.Key] = v
			for _, c := range f.Config {
				setConfig(&e, c.Env, v)
			}
		default: // text
			v, err := singleLineText(val)
			if err != nil {
				return nil, refuse(&f, err)
			}
			values[f.Key] = v
			for _, c := range f.Config {
				setConfig(&e, c.Env, v)
			}
		}
	}
	if kind != nil {
		if err := applyKind(&e, r, *kind, values, hosts, fields); err != nil {
			return nil, err
		}
	}
	out := []config.StaticToken{e}
	if err := checkHosts(out); err != nil {
		return nil, err
	}
	return out, nil
}

// knownAnswer reports whether k is a key BuildRecipe reads: a field, and for a
// recipe with kinds also the kind and each lookup's key.
func knownAnswer(r config.TokenRecipe, k string) bool {
	if slices.ContainsFunc(r.Fields, func(f config.RecipeField) bool { return f.Key == k }) {
		return true
	}
	return len(r.Kinds) > 0 && (k == config.RecipeKindKey ||
		slices.ContainsFunc(r.Lookups, func(l config.RecipeLookup) bool { return l.Key == k }))
}

// applyKind adds what the chosen kind makes: its egress hosts and its config
// rows. A Lookup part is read from fields[<lookup key>], which must fit the
// lookup's Match as a whole before it is used (it ends up in a URL path).
func applyKind(e *config.StaticToken, r config.TokenRecipe, k config.RecipeKind, values map[string]string, hosts map[string]config.TokenEgress, fields map[string]string) error {
	for _, h := range k.Hosts {
		e.Egress = append(e.Egress, config.TokenEgress{Host: h})
	}
	for _, key := range k.FieldHosts {
		e.Egress = append(e.Egress, hosts[key])
	}
	for _, c := range k.Config {
		var b strings.Builder
		for _, p := range c.Parts {
			switch {
			case p.Field != "":
				b.WriteString(values[p.Field])
			case p.Lookup != "":
				v, err := lookupValue(r, p.Lookup, fields[p.Lookup])
				if err != nil {
					return err
				}
				b.WriteString(v)
			default:
				b.WriteString(p.Text)
			}
		}
		setConfig(e, c.Env, b.String())
	}
	return nil
}

// lookupValue checks a lookup's value (looked up or typed) against its Match,
// wrapped so that an alternation cannot escape the anchors.
func lookupValue(r config.TokenRecipe, key, val string) (string, error) {
	i := slices.IndexFunc(r.Lookups, func(l config.RecipeLookup) bool { return l.Key == key })
	if i < 0 {
		return "", fmt.Errorf("no lookup %q", key)
	}
	l := r.Lookups[i]
	val = strings.TrimSpace(val)
	if !l.Accepts(val) {
		return "", refuseKey(key, lookupName(l.Label), errors.New("enter the "+l.Label))
	}
	return val, nil
}

// lookupName is the noun a lookup's refusal starts with: the label up to its
// parenthesis ("Cloud ID (from https://...)" gives "Cloud ID").
func lookupName(label string) string {
	if i := strings.Index(label, " ("); i > 0 {
		return label[:i]
	}
	return label
}

func setConfig(e *config.StaticToken, env, v string) {
	if e.ConfigEnv == nil {
		e.ConfigEnv = map[string]string{}
	}
	e.ConfigEnv[env] = v
}

func refuse(f *config.RecipeField, err error) error { return refuseKey(f.Key, f.Name, err) }

func refuseKey(key, name string, err error) error {
	return config.WithField(key, fmt.Errorf("%s: %w", name, err))
}

// plainReason is the refusal of a url field that must be the plain address. The
// example is the text in the parentheses of the field's label.
func plainReason(label string) string {
	if i, j := strings.LastIndex(label, "("), strings.LastIndex(label, ")"); i >= 0 && j > i+1 {
		return "use the plain address, such as " + label[i+1:j]
	}
	return "use the plain address: the scheme and the host, nothing after"
}

// singleLineText trims s and accepts one non-empty line with no control
// character, at most 1024 bytes.
func singleLineText(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", errors.New("required")
	case len(s) > 1024:
		return "", errors.New("too long")
	case strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return "", errors.New("must be on one line")
	}
	return s, nil
}

// checkHosts refuses an egress host that is an IP address or not a plain DNS
// name: it never reaches the manager, and the refusal sits next to the form.
func checkHosts(out []config.StaticToken) error {
	for _, e := range out {
		for _, h := range e.Egress {
			if n, ok := hostmatch.Normalize(h.Host); !ok || n != h.Host {
				return fmt.Errorf("host %q must be a DNS name (no IP address, no wildcard)", h.Host)
			}
		}
	}
	return nil
}

// RecoverFields is the inverse of BuildRecipe's field reading: the answers
// that would rebuild t from the recipe, for the edit form. Per field it takes
// the config value of the first row that is exactly the field's value (the
// fields' own rows first, then the rows of the token's own kind; a url comes
// back in the httpsBase form), so a token made before a row existed (Atlassian
// before ATLASSIAN_SITE_URL) is still read from another row of its kind. For a
// recipe with kinds it adds "kind", the token's kind id (the first kind's id
// for the default ""), and for each lookup of the recipe the value the token's own
// kind stored for it (see recoverLookup).
func RecoverFields(r config.TokenRecipe, t config.StaticToken) map[string]string {
	out := map[string]string{}
	for _, f := range r.Fields {
		var envs []string
		for _, c := range f.Config {
			if c.Suffix == "" {
				envs = append(envs, c.Env)
			}
		}
		// Only the token's own kind: another kind's row names another thing
		// (a scoped token's JIRA_URL is api.atlassian.com, not its site).
		if k, ok := r.Kind(t.Kind); ok {
			for _, c := range k.Config {
				if len(c.Parts) == 1 && c.Parts[0].Field == f.Key {
					envs = append(envs, c.Env)
				}
			}
		}
		for _, env := range envs {
			v, ok := t.ConfigEnv[env]
			if !ok {
				continue
			}
			if f.Kind == config.RecipeURL {
				_, _, base, err := httpsBase(v)
				if err != nil {
					continue
				}
				v = base
			}
			out[f.Key] = v
			break
		}
	}
	if len(r.Kinds) > 0 {
		if k, ok := r.Kind(t.Kind); ok {
			out[config.RecipeKindKey] = k.ID
			for _, l := range r.Lookups {
				if v, ok := recoverLookup(l, k, t); ok {
					out[l.Key] = v
				}
			}
		}
	}
	return out
}

// recoverLookup reads back a lookup value the token's own kind put in a config
// row: a row whose parts are some text, then exactly that lookup, then some
// text. If the stored value starts and ends with that text, the middle is the
// candidate, kept only if the lookup accepts it (it goes into a URL path, so a
// tampered row yields nothing).
func recoverLookup(l config.RecipeLookup, k config.RecipeKind, t config.StaticToken) (string, bool) {
	for _, c := range k.Config {
		var lead, trail strings.Builder
		seen, plain := false, true
		for _, p := range c.Parts {
			switch {
			case p.Field != "" || (p.Lookup != "" && p.Lookup != l.Key) || (p.Lookup != "" && seen):
				plain = false
			case p.Lookup != "":
				seen = true
			case seen:
				trail.WriteString(p.Text)
			default:
				lead.WriteString(p.Text)
			}
		}
		v, has := t.ConfigEnv[c.Env]
		if !plain || !seen || !has {
			continue
		}
		mid, ok := strings.CutPrefix(v, lead.String())
		if ok {
			mid, ok = strings.CutSuffix(mid, trail.String())
		}
		if ok && l.Accepts(mid) {
			return strings.TrimSpace(mid), true
		}
	}
	return "", false
}
