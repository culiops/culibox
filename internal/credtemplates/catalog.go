// Package credtemplates is the provider catalog behind the credentials screen's
// "Add token" tiles. It is code, not config: a small read-only table that only
// prefills the form. Build turns a template and its fields into token entries;
// StaticToken.Validate (run again by the credential manager) stays the
// authority on what is accepted.
//
// Every env name and host below was checked against the provider's own docs
// (URL in the comment above each template, checked 2026-10-20). Catalog
// entries are public egress only: a web-defined token never carries a private
// host.
package credtemplates

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// Option is one choice of a select field.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field is one input a template asks for. Kind is select, url or text.
type Field struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind"`
	Options []Option `json:"options,omitempty"`
	// When, when set, shows the field only while the form's field When.Key has
	// one of When.Values. It is derived from a token recipe's select options.
	When *Cond `json:"when,omitempty"`
	// Hint is one line shown under the field, from the recipe field's Hint.
	Hint string `json:"hint,omitempty"`
}

// Cond is the condition of a field that is asked for only for some answers to
// another (select) field.
type Cond struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// Template is one provider tile. Values holds one label per secret the template
// needs (Datadog needs two). Group is where the card is listed: tokens or github.
type Template struct {
	ID       string   `json:"id"`
	Provider string   `json:"provider"`
	Label    string   `json:"label"`
	Group    string   `json:"group"`
	Fields   []Field  `json:"fields"`
	Values   []string `json:"values"`
	// ValueHint is one line shown under the secret input, from the recipe
	// value's Hint.
	ValueHint string `json:"value_hint,omitempty"`
}

var (
	// Datadog site parameters. api.<site> is the API host for each.
	datadogSites = []Option{
		{"datadoghq.com", "US1 (datadoghq.com)"},
		{"us3.datadoghq.com", "US3 (us3.datadoghq.com)"},
		{"us5.datadoghq.com", "US5 (us5.datadoghq.com)"},
		{"datadoghq.eu", "EU (datadoghq.eu)"},
		{"ap1.datadoghq.com", "AP1 (ap1.datadoghq.com)"},
		{"ap2.datadoghq.com", "AP2 (ap2.datadoghq.com)"},
		{"uk1.datadoghq.com", "UK1 (uk1.datadoghq.com)"},
	}

	pagerdutyRegions = []Option{{"us", "US"}, {"eu", "EU"}}
)

// catalog is in tile order. The sentry, grafana and atlassian tiles are derived
// from the token recipes of the shipped Library entries of the same names
// (library.ShippedRecipes, #448): their fields, labels and the variables and
// hosts they set are data there, built by BuildRecipe. The docs checked for
// them are named beside those recipes in internal/library/shipped.go.
//
// Docs checked per template of the rest:
//
// datadog
//   - DD_API_KEY, DD_APP_KEY, DD_SITE (the site parameter, e.g. datadoghq.eu):
//     https://docs.datadoghq.com/security/code_security/secret_scanning/generic_ci_providers/
//   - site parameters: https://docs.datadoghq.com/getting_started/site/
//   - API host per site (api.<site>): https://docs.datadoghq.com/api/latest/authentication/
//
// pagerduty (DIFFERS from the spec table, which had PAGERDUTY_API_TOKEN: the
// provider's own tool reads PAGERDUTY_USER_API_KEY, and PAGERDUTY_API_HOST for EU)
//   - https://github.com/PagerDuty/pagerduty-mcp-server/blob/main/docs/configuration/environment-variables.md
//   - API hosts api.pagerduty.com / api.eu.pagerduty.com:
//     https://support.pagerduty.com/docs/service-regions
//
// atlassian (Atlassian Cloud, one API token for Jira and Confluence on the same
// site; Server and Data Center installs use "other"): recipe in
// internal/library/shipped.go
//
// github-pat
//   - GH_TOKEN (applies to github.com): https://cli.github.com/manual/gh_help_environment
//     api.github.com is the REST host, github.com the git host.
var catalog = []Template{
	recipeTile("sentry"),
	recipeTile("grafana"),
	{ID: "datadog", Provider: "datadog", Label: "Datadog", Group: "tokens", Values: []string{"API key", "Application key"},
		Fields: []Field{{Key: "site", Label: "Site", Kind: "select", Options: datadogSites}}},
	{ID: "pagerduty", Provider: "pagerduty", Label: "PagerDuty", Group: "tokens", Values: []string{"User API token"},
		Fields: []Field{{Key: "region", Label: "Service region", Kind: "select", Options: pagerdutyRegions}}},
	recipeTile("atlassian"),
	{ID: "github-pat", Provider: "github", Label: "GitHub personal access token", Group: "github", Values: []string{"Personal access token"}},
	{ID: "other", Provider: "other", Label: "Other", Group: "tokens", Values: []string{"Token"},
		Fields: []Field{
			{Key: "provider", Label: "Provider name", Kind: "text"},
			{Key: "env", Label: "Variable name(s), comma separated", Kind: "text"},
			{Key: "hosts", Label: "Host(s), comma separated (host or host:port)", Kind: "text"},
		}},
}

// recipes are the token recipes of the shipped Library entries, by entry name.
// A tile of the same id is built from one.
var recipes = library.ShippedRecipes()

// recipeTile is the tile of the shipped entry id, derived from its recipe: the
// provider and its label from the entry, one value label, and the recipe's
// fields in order. Kind email is shown as text, so the form is as it was and
// the email check runs in BuildRecipe.
func recipeTile(id string) Template {
	sr, ok := recipes[id]
	if !ok {
		panic("credtemplates: no shipped token recipe for " + id)
	}
	return RecipeForm(sr.Recipe, id, sr.Provider, sr.Label)
}

// RecipeForm is the form of a token recipe, in the shape of a tile: the same
// fields, in order, as the Credentials tile derived from it, so the two never
// differ. id is the tile id ("" for a Library entry with no tile). A field the
// recipe asks for only for some options of its select carries When.
//
// A recipe with kinds ends with a "Token kind" select (Detect first, the
// default, then each kind) and a text field per lookup, shown only for the
// kinds whose config or probe parts use that lookup (#460).
func RecipeForm(r config.TokenRecipe, id, provider, label string) Template {
	t := Template{ID: id, Provider: provider, Label: label, Group: "tokens", Values: []string{r.Value.Label}, ValueHint: r.Value.Hint, Fields: []Field{}}
	for _, f := range r.Fields {
		kind := f.Kind
		if kind == config.RecipeEmail {
			kind = "text"
		}
		tf := Field{Key: f.Key, Label: f.Label, Kind: kind, Hint: f.Hint}
		for _, o := range f.Options {
			tf.Options = append(tf.Options, Option{Value: o.Value, Label: o.Label})
		}
		if vals := r.When(f.Key); len(vals) > 0 {
			tf.When = &Cond{Key: r.Select().Key, Values: vals}
		}
		t.Fields = append(t.Fields, tf)
	}
	if len(r.Kinds) > 0 {
		t.Fields = append(t.Fields, kindFields(r)...)
	}
	return t
}

// kindFields are the form fields of a recipe with kinds: the kind select, then
// one text field per lookup that some kind uses.
func kindFields(r config.TokenRecipe) []Field {
	sel := Field{Key: config.RecipeKindKey, Label: "Token kind", Kind: "select",
		Options: []Option{{Value: config.RecipeKindDetect, Label: "Detect"}}}
	for _, k := range r.Kinds {
		sel.Options = append(sel.Options, Option{Value: k.ID, Label: k.Label})
	}
	out := []Field{sel}
	for _, l := range r.Lookups {
		var users []string
		for _, k := range r.Kinds {
			if kindUsesLookup(k, l.Key) {
				users = append(users, k.ID)
			}
		}
		if len(users) == 0 {
			continue
		}
		out = append(out, Field{Key: l.Key, Label: l.Label, Kind: "text", When: &Cond{Key: config.RecipeKindKey, Values: users}})
	}
	return out
}

// kindUsesLookup reports whether a part of the kind's config rows or probe URLs
// reads the lookup.
func kindUsesLookup(k config.RecipeKind, key string) bool {
	uses := func(parts []config.RecipePart) bool {
		return slices.ContainsFunc(parts, func(p config.RecipePart) bool { return p.Lookup == key })
	}
	return slices.ContainsFunc(k.Config, func(c config.RecipeKindConfig) bool { return uses(c.Parts) }) ||
		slices.ContainsFunc(k.Probes, func(p config.RecipeProbe) bool { return uses(p.URL) })
}

// TileID is the id of the Credentials tile derived from the Library entry of
// that name, or "" when no tile is. A token made from the entry records it as
// its Template, so the Credentials screen shows it under that tile.
func TileID(entry, provider string) string {
	if sr, ok := recipes[entry]; ok && sr.Provider == provider {
		return entry
	}
	return ""
}

// All returns the catalog. The caller may modify the result.
func All() []Template {
	out := make([]Template, len(catalog))
	for i, t := range catalog {
		t.Fields = slices.Clone(t.Fields)
		for j := range t.Fields {
			t.Fields[j].Options = slices.Clone(t.Fields[j].Options)
		}
		t.Values = slices.Clone(t.Values)
		for j, f := range t.Fields {
			if f.When != nil {
				w := *f.When
				w.Values = slices.Clone(w.Values)
				t.Fields[j].When = &w
			}
		}
		if t.Fields == nil {
			t.Fields = []Field{}
		}
		out[i] = t
	}
	return out
}

// Known reports whether id is a catalog template id.
func Known(id string) bool {
	return slices.ContainsFunc(catalog, func(t Template) bool { return t.ID == id })
}

func find(id string) (Template, bool) {
	for _, t := range catalog {
		if t.ID == id {
			return t, true
		}
	}
	return Template{}, false
}

// Build makes the token entries for a template. The entries carry Provider,
// Template (the catalog id; empty for "other", which stays fully editable),
// Env, ConfigEnv and public Egress. Value is left empty: the credential manager
// fills {type: store, id} when it stores the secret. Datadog returns two entries,
// <name>-api and <name>-app. Build does not run StaticToken.Validate (there is
// no value yet); the manager does, on the merged set.
func Build(id, name, label string, prod bool, fields map[string]string) ([]config.StaticToken, error) {
	t, ok := find(id)
	if !ok {
		return nil, fmt.Errorf("unknown template %q", id)
	}
	// A recipe tile also takes the answers its recipe reads that the tile's form
	// does not list: the kind and each lookup's value (#460).
	sr, isRecipe := recipes[id]
	for k := range fields {
		if !slices.ContainsFunc(t.Fields, func(f Field) bool { return f.Key == k }) && !(isRecipe && knownAnswer(sr.Recipe, k)) {
			return nil, fmt.Errorf("template %s has no field %q", id, k)
		}
	}
	base := config.StaticToken{Provider: t.Provider, Template: id, Label: label, Prod: prod}

	var out []config.StaticToken
	var err error
	switch id {
	case "datadog":
		out, err = buildDatadog(base, name, fields)
	case "pagerduty":
		out, err = buildPagerDuty(base, name, fields)
	case "github-pat":
		e := base
		e.Name, e.Env = name, []string{"GH_TOKEN"}
		e.Egress = []config.TokenEgress{{Host: "api.github.com"}, {Host: "github.com"}}
		out = one(e, t.Label)
	case "other":
		out, err = buildOther(base, name, fields)
	default:
		if !isRecipe {
			return nil, fmt.Errorf("template %q has no builder", id)
		}
		// The tile's own label and prod flag are the caller's: BuildRecipe
		// takes them as arguments.
		return BuildRecipe(sr.Recipe, sr.Provider, sr.Label, id, name, label, prod, fields)
	}
	if err != nil {
		return nil, err
	}
	if err := checkHosts(out); err != nil {
		return nil, err
	}
	return out, nil
}

// one finishes a single-entry template: an empty label becomes the default.
func one(e config.StaticToken, def string) []config.StaticToken {
	if e.Label == "" {
		e.Label = def
	}
	return []config.StaticToken{e}
}

func choice(opts []Option, v, what string) error {
	if !slices.ContainsFunc(opts, func(o Option) bool { return o.Value == v }) {
		return fmt.Errorf("%s: choose one of the listed options", what)
	}
	return nil
}

// singleLineEmail trims s and accepts one line of at most 254 bytes with
// exactly one "@" and no white space or control character.
func singleLineEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("required")
	}
	if len(s) > 254 {
		return "", errors.New("too long")
	}
	if strings.Count(s, "@") != 1 || strings.HasPrefix(s, "@") || strings.HasSuffix(s, "@") ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", errors.New("must be an email address on one line")
	}
	return s, nil
}

func buildDatadog(base config.StaticToken, name string, f map[string]string) ([]config.StaticToken, error) {
	site := f["site"]
	if err := choice(datadogSites, site, "site"); err != nil {
		return nil, err
	}
	mk := func(suffix, env, def string) config.StaticToken {
		e := base
		e.Name, e.Env = name+suffix, []string{env}
		e.ConfigEnv = map[string]string{"DD_SITE": site}
		e.Egress = []config.TokenEgress{{Host: "api." + site}}
		if e.Label == "" {
			e.Label = def
		}
		return e
	}
	return []config.StaticToken{mk("-api", "DD_API_KEY", "Datadog API key"), mk("-app", "DD_APP_KEY", "Datadog app key")}, nil
}

func buildPagerDuty(base config.StaticToken, name string, f map[string]string) ([]config.StaticToken, error) {
	e := base
	e.Name, e.Env = name, []string{"PAGERDUTY_USER_API_KEY"}
	switch f["region"] {
	case "us":
		e.Egress = []config.TokenEgress{{Host: "api.pagerduty.com"}}
	case "eu":
		e.Egress = []config.TokenEgress{{Host: "api.eu.pagerduty.com"}}
		e.ConfigEnv = map[string]string{"PAGERDUTY_API_HOST": "https://api.eu.pagerduty.com"}
	default:
		return nil, errors.New("region: choose one of the listed options")
	}
	return one(e, "PagerDuty"), nil
}

func buildOther(base config.StaticToken, name string, f map[string]string) ([]config.StaticToken, error) {
	e := base
	e.Name, e.Template, e.Provider = name, "", strings.TrimSpace(f["provider"])
	for _, n := range splitList(f["env"]) {
		e.Env = append(e.Env, n)
	}
	if len(e.Env) == 0 {
		return nil, errors.New("env: name at least one variable")
	}
	for _, h := range splitList(f["hosts"]) {
		host, port := h, 0
		if i := strings.LastIndex(h, ":"); i >= 0 {
			p, err := strconv.Atoi(h[i+1:])
			if err != nil || p < 1 || p > 65535 {
				return nil, fmt.Errorf("hosts: %q has an invalid port", h)
			}
			host, port = h[:i], p
			if port == 443 {
				port = 0
			}
		}
		e.Egress = append(e.Egress, config.TokenEgress{Host: strings.ToLower(host), Port: port})
	}
	if len(e.Egress) == 0 {
		return nil, errors.New("hosts: name at least one host")
	}
	return []config.StaticToken{e}, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		out = append(out, p)
	}
	return out
}

// httpsBase is config.HTTPSBase: the form BuildRecipe normalises a url field to.
func httpsBase(raw string) (host string, port int, base string, err error) {
	return config.HTTPSBase(raw)
}
