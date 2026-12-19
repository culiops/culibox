package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/hostmatch"
)

// A TokenRecipe says, as data, how a token for one provider is made: the one
// secret, and the fields the user fills in (a region, an address, an email).
// credtemplates.BuildRecipe turns a recipe and the user's answers into a
// StaticToken. The vocabulary is closed: it is exactly what the shipped
// recipes need, with no template and no placeholder. A piece a later recipe
// needs is added here, as data.
//
// Kinds, Lookups, Warnings and every Hint make the host send requests or
// carry the user's secret to an address the recipe names, so they are accepted
// only on a shipped entry (internal/library/shipped.go), never on one a user
// adds. Shipped recipes live in code, not in library.json, so the new keys need
// no Library FormatVersion bump. HasShippedOnly says whether a recipe uses any
// of them. StaticToken.Validate stays the authority on the token it makes.
type TokenRecipe struct {
	Value  RecipeValue   `json:"value"`
	Fields []RecipeField `json:"fields,omitempty"`
	// Kinds are the ways one provider's token can differ (Atlassian classic and
	// scoped). The first is the default. Shipped only.
	Kinds []RecipeKind `json:"kinds,omitempty"`
	// Lookups read one public value from a url field's host. Shipped only.
	Lookups []RecipeLookup `json:"lookups,omitempty"`
	// Warnings are checked offline against the pasted value. Shipped only.
	Warnings []RecipeWarning `json:"warnings,omitempty"`
}

// RecipeValue is the one secret: its label in the form, and every variable
// that carries it (Atlassian: JIRA_API_TOKEN and CONFLUENCE_API_TOKEN).
type RecipeValue struct {
	Label string   `json:"label"`
	Env   []string `json:"env"`
	Hint  string   `json:"hint,omitempty"`
}

// Field kinds.
const (
	RecipeSelect = "select"
	RecipeURL    = "url"
	RecipeText   = "text"
	RecipeEmail  = "email"
)

// RecipeField is one input, in form order. Name is the noun refusals use
// ("stack URL"). Plain and Hosts are for a url field: Plain wants scheme and
// host only, Hosts makes the address's host (and port) an egress host. Config
// writes the field's value into config variables.
type RecipeField struct {
	Key     string         `json:"key"`
	Label   string         `json:"label"`
	Name    string         `json:"name"`
	Kind    string         `json:"kind"`
	Options []RecipeOption `json:"options,omitempty"`
	Plain   bool           `json:"plain,omitempty"`
	Hosts   bool           `json:"hosts,omitempty"`
	Config  []RecipeConfig `json:"config,omitempty"`
	Hint    string         `json:"hint,omitempty"`
}

// RecipeOption is one choice of the select field. Hosts are the egress hosts
// when it is chosen. Needs names the fields that are required, and used, only
// with this option.
type RecipeOption struct {
	Value string   `json:"value"`
	Label string   `json:"label"`
	Hosts []string `json:"hosts,omitempty"`
	Needs []string `json:"needs,omitempty"`
}

// RecipeConfig is one config variable a field's value is written to. Suffix is
// appended to a url's value ("/wiki"): a fixed string.
type RecipeConfig struct {
	Env    string `json:"env"`
	Suffix string `json:"suffix,omitempty"`
}

// RecipePart is one piece of a config value or a probe URL: a fixed string, a
// field's value, or a lookup's output. Exactly one is set.
type RecipePart struct {
	Text   string `json:"text,omitempty"`
	Field  string `json:"field,omitempty"`
	Lookup string `json:"lookup,omitempty"`
}

// RecipeKindConfig is one config variable of a kind, built from Parts.
type RecipeKindConfig struct {
	Env   string       `json:"env"`
	Parts []RecipePart `json:"parts"`
}

// RecipeProbe is one GET that proves a token is of a kind: URL is built like a
// config row, User is the key of the field that holds the basic-auth user, and
// the secret is the password. A 2xx answer is a match.
type RecipeProbe struct {
	URL  []RecipePart `json:"url"`
	User string       `json:"user"`
}

// RecipeKind is one kind of token of a provider. Env are the variables that
// carry the secret (a subset of the recipe value's), Config its own config
// rows, Hosts the fixed egress hosts and FieldHosts the url fields whose host
// opens. Scopes is the one line the "valid token, missing scope" outcome shows.
type RecipeKind struct {
	ID         string             `json:"id"`
	Label      string             `json:"label"`
	Env        []string           `json:"env"`
	Config     []RecipeKindConfig `json:"config,omitempty"`
	Hosts      []string           `json:"hosts,omitempty"`
	FieldHosts []string           `json:"field_hosts,omitempty"`
	Probes     []RecipeProbe      `json:"probes,omitempty"`
	Scopes     string             `json:"scopes,omitempty"`
}

// RecipeLookup reads one public, unauthenticated JSON value (the token is
// never sent) from the host of the url field Field, at Path. JSON names the
// key to read, Match is the anchored regex the value must fit before it is
// used, and HostSuffixes (each starting with ".") limit which hosts it asks.
type RecipeLookup struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	Field        string   `json:"field"`
	Path         string   `json:"path"`
	JSON         string   `json:"json"`
	Match        string   `json:"match"`
	HostSuffixes []string `json:"host_suffixes"`
}

// RecipeWarning is a line shown after save when the pasted value starts with
// Prefix. It never refuses the value.
type RecipeWarning struct {
	Prefix  string `json:"prefix"`
	Warning string `json:"warning"`
}

// Reserved fields keys: the chosen kind rides in the fields map under
// RecipeKindKey, and RecipeKindDetect asks for detection.
const (
	RecipeKindKey    = "kind"
	RecipeKindDetect = "detect"
)

const (
	minRecipeKinds   = 2
	maxRecipeKinds   = 4
	maxRecipeProbes  = 4
	maxRecipeLookups = 2
	maxRecipeWarns   = 8
	minWarnPrefix    = 3
	maxWarnPrefix    = 32
	maxRecipeFields  = 8
	maxRecipeOptions = 32
	maxRecipeText    = 200
	maxRecipeSuffix  = 32
)

var recipeKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// A kind id is a key that may also hold "-": the spec's ids are jira-scoped
// and confluence-scoped.
var recipeKindIDRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Clone returns a deep copy of r.
func (r TokenRecipe) Clone() TokenRecipe {
	r.Value.Env = slices.Clone(r.Value.Env)
	r.Kinds = cloneKinds(r.Kinds)
	if r.Lookups != nil {
		ls := make([]RecipeLookup, len(r.Lookups))
		for i, l := range r.Lookups {
			l.HostSuffixes = slices.Clone(l.HostSuffixes)
			ls[i] = l
		}
		r.Lookups = ls
	}
	r.Warnings = slices.Clone(r.Warnings)
	if r.Fields != nil {
		fs := make([]RecipeField, len(r.Fields))
		for i, f := range r.Fields {
			f.Config = slices.Clone(f.Config)
			if f.Options != nil {
				os := make([]RecipeOption, len(f.Options))
				for j, o := range f.Options {
					o.Hosts = slices.Clone(o.Hosts)
					o.Needs = slices.Clone(o.Needs)
					os[j] = o
				}
				f.Options = os
			}
			fs[i] = f
		}
		r.Fields = fs
	}
	return r
}

func cloneKinds(in []RecipeKind) []RecipeKind {
	if in == nil {
		return nil
	}
	out := make([]RecipeKind, len(in))
	for i, k := range in {
		k.Env = slices.Clone(k.Env)
		k.Hosts = slices.Clone(k.Hosts)
		k.FieldHosts = slices.Clone(k.FieldHosts)
		if k.Config != nil {
			cs := make([]RecipeKindConfig, len(k.Config))
			for j, c := range k.Config {
				c.Parts = slices.Clone(c.Parts)
				cs[j] = c
			}
			k.Config = cs
		}
		if k.Probes != nil {
			ps := make([]RecipeProbe, len(k.Probes))
			for j, p := range k.Probes {
				p.URL = slices.Clone(p.URL)
				ps[j] = p
			}
			k.Probes = ps
		}
		out[i] = k
	}
	return out
}

// HasShippedOnly reports whether the recipe uses a key that only a shipped
// entry may carry: kinds, lookups, prefix warnings or a hint.
func (r TokenRecipe) HasShippedOnly() bool {
	if len(r.Kinds) > 0 || len(r.Lookups) > 0 || len(r.Warnings) > 0 || r.Value.Hint != "" {
		return true
	}
	return slices.ContainsFunc(r.Fields, func(f RecipeField) bool { return f.Hint != "" })
}

// Kind returns the kind with that id; the empty id is the default, the first
// kind. ok is false when there is no such kind.
func (r TokenRecipe) Kind(id string) (RecipeKind, bool) {
	if id == "" {
		if len(r.Kinds) == 0 {
			return RecipeKind{}, false
		}
		return r.Kinds[0], true
	}
	for _, k := range r.Kinds {
		if k.ID == id {
			return k, true
		}
	}
	return RecipeKind{}, false
}

// KindEnvs is the union of the kinds' secret variables, in kind order.
func (r TokenRecipe) KindEnvs() []string {
	var out []string
	for _, k := range r.Kinds {
		for _, e := range k.Env {
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	return out
}

// Select returns the recipe's select field, or nil when it has none.
func (r TokenRecipe) Select() *RecipeField {
	for i := range r.Fields {
		if r.Fields[i].Kind == RecipeSelect {
			return &r.Fields[i]
		}
	}
	return nil
}

// When returns the select values for which the field key is asked for: the
// options whose Needs name it, in option order. It is nil when the field is
// always shown.
func (r TokenRecipe) When(key string) []string {
	sel := r.Select()
	if sel == nil {
		return nil
	}
	var out []string
	for _, o := range sel.Options {
		if slices.Contains(o.Needs, key) {
			out = append(out, o.Value)
		}
	}
	return out
}

// AlwaysShown reports whether the field key is asked for whatever the select
// says (no option names it in Needs).
func (r TokenRecipe) AlwaysShown(key string) bool { return len(r.When(key)) == 0 }

// Validate checks the recipe's shape. It never reads a value.
func (r TokenRecipe) Validate() error {
	bad := func(format string, a ...any) error { return fmt.Errorf("token recipe: "+format, a...) }
	if err := recipeText(r.Value.Label); err != nil {
		return bad("value label: %v", err)
	}
	if n := len(r.Value.Env); n < 1 || n > maxTokenEnv {
		return bad("the secret needs 1 to %d variable names, got %d", maxTokenEnv, n)
	}
	for i, n := range r.Value.Env {
		if err := recipeEnv(n); err != nil {
			return bad("value env: %v", err)
		}
		if slices.Contains(r.Value.Env[:i], n) {
			return bad("value env: %q is listed twice", n)
		}
	}
	if err := recipeHint(r.Value.Hint); err != nil {
		return bad("value hint: %v", err)
	}
	if len(r.Fields) > maxRecipeFields {
		return bad("at most %d fields, got %d", maxRecipeFields, len(r.Fields))
	}
	keys := map[string]*RecipeField{}
	selects := 0
	for i := range r.Fields {
		f := &r.Fields[i]
		if !recipeKeyRe.MatchString(f.Key) {
			return bad("field key %q must be lowercase letters, digits and _", f.Key)
		}
		if keys[f.Key] != nil {
			return bad("field key %q is used twice", f.Key)
		}
		keys[f.Key] = f
		if f.Kind == RecipeSelect {
			selects++
		}
		if err := recipeHint(f.Hint); err != nil {
			return bad("field %q hint: %v", f.Key, err)
		}
	}
	if selects > 1 {
		return bad("at most one select field")
	}
	configEnv := map[string]bool{}
	for i := range r.Fields {
		if err := r.validateField(&r.Fields[i], keys, configEnv); err != nil {
			return bad("field %q: %v", r.Fields[i].Key, err)
		}
	}
	if err := r.validateKinds(keys, configEnv); err != nil {
		return err
	}
	if err := r.validateLookups(keys); err != nil {
		return err
	}
	if len(r.Warnings) > maxRecipeWarns {
		return bad("at most %d prefix warnings, got %d", maxRecipeWarns, len(r.Warnings))
	}
	for _, w := range r.Warnings {
		if n := len(w.Prefix); n < minWarnPrefix || n > maxWarnPrefix || hasControl(w.Prefix) {
			return bad("warning prefix %q: %d to %d characters, no control characters", w.Prefix, minWarnPrefix, maxWarnPrefix)
		}
		if err := recipeText(w.Warning); err != nil {
			return bad("warning for %q: %v", w.Prefix, err)
		}
	}
	// With kinds, each kind opens its own hosts (checked in validateKinds).
	if len(r.Kinds) > 0 {
		return nil
	}
	// Every way through the form gives at least one egress host: a url field
	// that is always asked for and sets Hosts, or a select whose every option
	// carries hosts or needs such a field.
	for _, f := range r.Fields {
		if f.Kind == RecipeURL && f.Hosts && r.AlwaysShown(f.Key) {
			return nil
		}
	}
	sel := r.Select()
	if sel == nil {
		return bad("no field gives an egress host")
	}
	for _, o := range sel.Options {
		if len(o.Hosts) > 0 {
			continue
		}
		if !slices.ContainsFunc(o.Needs, func(k string) bool { return keys[k].Hosts }) {
			return bad("option %q of %q gives no egress host", o.Value, sel.Key)
		}
	}
	return nil
}

func (r TokenRecipe) validateField(f *RecipeField, keys map[string]*RecipeField, configEnv map[string]bool) error {
	if err := recipeText(f.Label); err != nil {
		return fmt.Errorf("label: %v", err)
	}
	if err := recipeText(f.Name); err != nil {
		return fmt.Errorf("name: %v", err)
	}
	switch f.Kind {
	case RecipeSelect, RecipeURL, RecipeText, RecipeEmail:
	default:
		return fmt.Errorf("kind %q is not select, url, text or email", f.Kind)
	}
	if f.Kind != RecipeSelect && len(f.Options) > 0 {
		return errors.New("only a select has options")
	}
	if f.Kind != RecipeURL && (f.Plain || f.Hosts) {
		return errors.New("plain and hosts are for a url field")
	}
	if f.Kind == RecipeSelect && len(f.Config) > 0 {
		return errors.New("a select writes no config variable")
	}
	if f.Kind == RecipeSelect {
		if n := len(f.Options); n < 1 || n > maxRecipeOptions {
			return fmt.Errorf("a select needs 1 to %d options, got %d", maxRecipeOptions, n)
		}
	}
	for i, o := range f.Options {
		if err := recipeText(o.Value); err != nil {
			return fmt.Errorf("option value: %v", err)
		}
		if err := recipeText(o.Label); err != nil {
			return fmt.Errorf("option label: %v", err)
		}
		if slices.ContainsFunc(f.Options[:i], func(p RecipeOption) bool { return p.Value == o.Value }) {
			return fmt.Errorf("option %q is listed twice", o.Value)
		}
		for _, h := range o.Hosts {
			if n, ok := hostmatch.Normalize(h); !ok || n != h || strings.Contains(h, "*") {
				return fmt.Errorf("option %q: host %q must be an exact lowercase DNS name (no wildcard, no IP address)", o.Value, h)
			}
		}
		for j, k := range o.Needs {
			t := keys[k]
			switch {
			case t == nil:
				return fmt.Errorf("option %q needs %q, which is not a field", o.Value, k)
			case t.Kind == RecipeSelect:
				return fmt.Errorf("option %q needs the select %q", o.Value, k)
			case slices.Contains(o.Needs[:j], k):
				return fmt.Errorf("option %q needs %q twice", o.Value, k)
			}
		}
	}
	for _, c := range f.Config {
		if err := recipeEnv(c.Env); err != nil {
			return fmt.Errorf("config env: %v", err)
		}
		if slices.Contains(r.Value.Env, c.Env) {
			return fmt.Errorf("config env %q is also the secret's", c.Env)
		}
		if configEnv[c.Env] {
			return fmt.Errorf("config env %q is set twice", c.Env)
		}
		configEnv[c.Env] = true
		if c.Suffix != "" && f.Kind != RecipeURL {
			return errors.New("a suffix is for a url field")
		}
		// A suffix is a path appended to the address. Without the leading "/"
		// and the bans, "@host" would turn https://a into https://a@host.
		if c.Suffix != "" && (!strings.HasPrefix(c.Suffix, "/") || strings.ContainsAny(c.Suffix, "@?#\\")) {
			return fmt.Errorf("suffix %q: must start with / and hold none of @ ? # \\", c.Suffix)
		}
		if len(c.Suffix) > maxRecipeSuffix || hasControl(c.Suffix) || strings.ContainsAny(c.Suffix, " \t") {
			return fmt.Errorf("suffix %q: at most %d characters, no white space", c.Suffix, maxRecipeSuffix)
		}
	}
	return nil
}

func recipeEnv(n string) error {
	switch {
	case !ValidEnvName(n):
		return fmt.Errorf("%q is not a valid variable name", n)
	case TokenEnvDenied(n):
		return fmt.Errorf("%q changes how programs run or connect and cannot be set", n)
	}
	return nil
}

func recipeText(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("required")
	}
	if len(s) > maxRecipeText || hasControl(s) {
		return fmt.Errorf("at most %d characters, no control characters", maxRecipeText)
	}
	return nil
}

func recipeHint(s string) error {
	if len(s) > maxRecipeText || hasControl(s) {
		return fmt.Errorf("at most %d characters, no control characters", maxRecipeText)
	}
	return nil
}

// validateKinds checks the kinds. fieldConfig is the set of config variables
// the fields write, which a kind's config must not repeat: field-level config
// holds only rows common to every kind.
func (r TokenRecipe) validateKinds(keys map[string]*RecipeField, fieldConfig map[string]bool) error {
	bad := func(format string, a ...any) error { return fmt.Errorf("token recipe: "+format, a...) }
	if len(r.Kinds) == 0 {
		return nil
	}
	if n := len(r.Kinds); n < minRecipeKinds || n > maxRecipeKinds {
		return bad("%d to %d kinds, got %d", minRecipeKinds, maxRecipeKinds, n)
	}
	if r.Select() != nil {
		return bad("a recipe with kinds has no select field: the kind is the choice")
	}
	if keys[RecipeKindKey] != nil {
		return bad("field key %q is reserved for the kind", RecipeKindKey)
	}
	// Hosts come only from the kinds (Hosts, FieldHosts): a field that opened
	// its host for every kind would give a scoped token the site's egress.
	for _, f := range r.Fields {
		if f.Hosts {
			return bad("field %q sets hosts: a recipe with kinds takes its hosts from the kinds only", f.Key)
		}
	}
	for i, k := range r.Kinds {
		if !recipeKindIDRe.MatchString(k.ID) || k.ID == RecipeKindDetect {
			return bad("kind id %q must be lowercase letters, digits, _ and -, and not %q", k.ID, RecipeKindDetect)
		}
		if slices.ContainsFunc(r.Kinds[:i], func(p RecipeKind) bool { return p.ID == k.ID }) {
			return bad("kind id %q is used twice", k.ID)
		}
		if err := r.validateKind(k, keys, fieldConfig); err != nil {
			return bad("kind %q: %v", k.ID, err)
		}
	}
	return nil
}

func (r TokenRecipe) validateKind(k RecipeKind, keys map[string]*RecipeField, fieldConfig map[string]bool) error {
	if err := recipeText(k.Label); err != nil {
		return fmt.Errorf("label: %v", err)
	}
	if err := recipeHint(k.Scopes); err != nil {
		return fmt.Errorf("scopes: %v", err)
	}
	if len(k.Env) == 0 {
		return errors.New("the secret needs at least one variable name")
	}
	for i, e := range k.Env {
		if !slices.Contains(r.Value.Env, e) {
			return fmt.Errorf("env %q is not one of the secret's variables", e)
		}
		if slices.Contains(k.Env[:i], e) {
			return fmt.Errorf("env %q is listed twice", e)
		}
	}
	seen := map[string]bool{}
	for _, c := range k.Config {
		if err := recipeEnv(c.Env); err != nil {
			return fmt.Errorf("config env: %v", err)
		}
		if slices.Contains(r.Value.Env, c.Env) {
			return fmt.Errorf("config env %q is also the secret's", c.Env)
		}
		if seen[c.Env] {
			return fmt.Errorf("config env %q is set twice", c.Env)
		}
		seen[c.Env] = true
		if fieldConfig[c.Env] {
			return fmt.Errorf("config env %q is also set by a field, which holds only rows common to all kinds", c.Env)
		}
		if len(c.Parts) == 0 {
			return fmt.Errorf("config env %q has no parts", c.Env)
		}
		if err := r.validateParts(c.Parts, keys, false); err != nil {
			return fmt.Errorf("config env %q: %v", c.Env, err)
		}
	}
	for _, h := range k.Hosts {
		if n, ok := hostmatch.Normalize(h); !ok || n != h || strings.Contains(h, "*") {
			return fmt.Errorf("host %q must be an exact lowercase DNS name (no wildcard, no IP address)", h)
		}
	}
	for _, f := range k.FieldHosts {
		if t := keys[f]; t == nil || t.Kind != RecipeURL {
			return fmt.Errorf("field host %q is not a url field", f)
		}
	}
	if len(k.Hosts)+len(k.FieldHosts) == 0 {
		return errors.New("opens no egress host")
	}
	if len(k.Probes) > maxRecipeProbes {
		return fmt.Errorf("at most %d probes, got %d", maxRecipeProbes, len(k.Probes))
	}
	for i, p := range k.Probes {
		if err := r.validateProbe(p, keys); err != nil {
			return fmt.Errorf("probe %d: %v", i+1, err)
		}
	}
	return nil
}

func (r TokenRecipe) validateProbe(p RecipeProbe, keys map[string]*RecipeField) error {
	if len(p.URL) == 0 {
		return errors.New("no url")
	}
	// The last part, when it is fixed text, may end the URL with a query
	// ("/api/v2/pages?limit=1"); nothing else in a probe may.
	if err := r.validateParts(p.URL, keys, true); err != nil {
		return err
	}
	switch first := p.URL[0]; {
	case first.Text != "":
		if !strings.HasPrefix(first.Text, "https://") {
			return errors.New("url must start with https://")
		}
	case first.Field != "":
		if keys[first.Field].Kind != RecipeURL {
			return fmt.Errorf("url starts with field %q, which is not a url field", first.Field)
		}
	default:
		return errors.New("url must start with https:// text or a url field")
	}
	if t := keys[p.User]; t == nil || (t.Kind != RecipeEmail && t.Kind != RecipeText) {
		return fmt.Errorf("user %q is not an email or text field", p.User)
	}
	return nil
}

// validateParts checks that each part sets exactly one thing, that a field or
// lookup it names exists, and that fixed text cannot change an address's host
// or cut it short. With lastQuery the last part, if fixed text, may hold "?".
func (r TokenRecipe) validateParts(parts []RecipePart, keys map[string]*RecipeField, lastQuery bool) error {
	for i, p := range parts {
		n := 0
		for _, s := range []string{p.Text, p.Field, p.Lookup} {
			if s != "" {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("part %d must set exactly one of text, field and lookup", i+1)
		}
		switch {
		case p.Field != "":
			if keys[p.Field] == nil {
				return fmt.Errorf("part %d: %q is not a field", i+1, p.Field)
			}
		case p.Lookup != "":
			if !slices.ContainsFunc(r.Lookups, func(l RecipeLookup) bool { return l.Key == p.Lookup }) {
				return fmt.Errorf("part %d: %q is not a lookup", i+1, p.Lookup)
			}
		default:
			banned := "@?#\\"
			if lastQuery && i == len(parts)-1 {
				banned = "@#\\"
			}
			if len(p.Text) > maxRecipeText || hasControl(p.Text) || strings.ContainsAny(p.Text, banned) {
				return fmt.Errorf("part %d: text is at most %d characters and holds no control character and none of %s", i+1, maxRecipeText, banned)
			}
		}
	}
	return nil
}

func (r TokenRecipe) validateLookups(keys map[string]*RecipeField) error {
	bad := func(format string, a ...any) error { return fmt.Errorf("token recipe: "+format, a...) }
	if len(r.Lookups) > maxRecipeLookups {
		return bad("at most %d lookups, got %d", maxRecipeLookups, len(r.Lookups))
	}
	for i, l := range r.Lookups {
		switch {
		case !recipeKeyRe.MatchString(l.Key):
			return bad("lookup key %q must be lowercase letters, digits and _", l.Key)
		case keys[l.Key] != nil || l.Key == RecipeKindKey:
			return bad("lookup key %q is a field key or reserved", l.Key)
		case slices.ContainsFunc(r.Lookups[:i], func(p RecipeLookup) bool { return p.Key == l.Key }):
			return bad("lookup key %q is used twice", l.Key)
		}
		if err := recipeText(l.Label); err != nil {
			return bad("lookup %q label: %v", l.Key, err)
		}
		if t := keys[l.Field]; t == nil || t.Kind != RecipeURL {
			return bad("lookup %q: %q is not a url field", l.Key, l.Field)
		}
		if !strings.HasPrefix(l.Path, "/") || strings.ContainsAny(l.Path, "?#@\\") || len(l.Path) > maxRecipeText || hasControl(l.Path) {
			return bad("lookup %q path %q: must start with / and hold none of ? # @ \\", l.Key, l.Path)
		}
		if err := recipeText(l.JSON); err != nil {
			return bad("lookup %q json key: %v", l.Key, err)
		}
		if !strings.HasPrefix(l.Match, "^") || !strings.HasSuffix(l.Match, "$") {
			return bad("lookup %q match must be anchored with ^ and $", l.Key)
		}
		if _, err := regexp.Compile(l.Match); err != nil {
			return bad("lookup %q match: %v", l.Key, err)
		}
		if len(l.HostSuffixes) == 0 {
			return bad("lookup %q needs at least one host suffix", l.Key)
		}
		for _, h := range l.HostSuffixes {
			if len(h) < 2 || !strings.HasPrefix(h, ".") || len(h) > maxRecipeText || hasControl(h) {
				return bad("lookup %q host suffix %q must start with .", l.Key, h)
			}
		}
	}
	return nil
}

// Accepts reports whether v, trimmed, fits the lookup's Match as a whole. The
// pattern is wrapped so that an alternation cannot escape the anchors. A value
// is used (in a URL path, in a config row) only after this says yes, whether it
// was read from the provider or typed.
func (l RecipeLookup) Accepts(v string) bool {
	re, err := regexp.Compile(`^(?:` + l.Match + `)$`)
	return err == nil && re.MatchString(strings.TrimSpace(v))
}
