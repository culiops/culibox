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
// needs is added with a library FormatVersion bump, because decoding is lenient
// and an older build would otherwise ignore the new key and build a token
// without it. StaticToken.Validate stays the authority on the token it makes.
type TokenRecipe struct {
	Value  RecipeValue   `json:"value"`
	Fields []RecipeField `json:"fields,omitempty"`
}

// RecipeValue is the one secret: its label in the form, and every variable
// that carries it (Atlassian: JIRA_API_TOKEN and CONFLUENCE_API_TOKEN).
type RecipeValue struct {
	Label string   `json:"label"`
	Env   []string `json:"env"`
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

const (
	maxRecipeFields  = 8
	maxRecipeOptions = 32
	maxRecipeText    = 200
	maxRecipeSuffix  = 32
)

var recipeKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// Clone returns a deep copy of r.
func (r TokenRecipe) Clone() TokenRecipe {
	r.Value.Env = slices.Clone(r.Value.Env)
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
