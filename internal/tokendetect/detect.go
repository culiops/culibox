// Package tokendetect finds out which kind of token a user pasted, by running
// the lookups and probes of the token's recipe (internal/config.TokenRecipe).
// It knows no provider: every address, path and word comes from the recipe.
//
// Every request is a GET to https://<host>:443 through a client the caller
// pins (egress.PinnedClient: no proxy, no redirect, no private address). A
// lookup never carries the secret. A probe carries it only in its
// Authorization: Basic header, never in a URL. A response body is read up to
// 64 KiB, used for nothing but a lookup's JSON value, and never kept, logged or
// put into a Row, a Line or an error. Each request is audited through
// Detector.Record before the next one is made.
package tokendetect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/hostmatch"
)

// The advice that ends a line which only a create form can act on: it has a
// Choose... select and the fields to ask for. An edit form has neither, so the
// edit path strips these (see StripAdvice).
const (
	AdviceChooseKind = "; choose the kind yourself"
	AdviceEnterIt    = "; enter it yourself"
)

// StripAdvice is line without a trailing AdviceChooseKind or AdviceEnterIt, and
// whether it had one.
func StripAdvice(line string) (string, bool) {
	for _, a := range []string{AdviceChooseKind, AdviceEnterIt} {
		if strings.HasSuffix(line, a) {
			return strings.TrimSuffix(line, a), true
		}
	}
	return line, false
}

// maxBody is the most of a response body this package reads.
const maxBody = 64 << 10

// requestTimeout bounds every request, whatever the client it is given does.
var requestTimeout = 5 * time.Second

// ErrAudit is the answer when a request could not be audited (or there is no
// way to audit it): nothing further is sent, and the caller must not save.
var ErrAudit = errors.New("tokendetect: audit failed")

// Row is what the audit keeps of one request: which step, which kind was being
// tried, the host, and the HTTP status or the class of the failure. Never the
// secret, a URL or a body.
type Row struct {
	Step     string // "lookup" or "probe"
	Kind     string // the kind id for a probe, "" for a lookup
	Host     string
	Status   int    // the HTTP status, 0 when no response came
	ErrClass string // "timeout", "refused-address", "network", "bad-host" or ""
}

// Outcome is a Row and the plain words that say what it means.
type Outcome struct {
	Row
	Line string
}

// Detector runs lookups and probes. Both fields are required.
type Detector struct {
	// Client returns the client for a host: one that reaches only that host on
	// 443 and never follows a redirect, with a 5 s timeout (production:
	// egress.PinnedClient(host, dialer, 5*time.Second)).
	Client func(host string) *http.Client
	// Record audits one request. An error aborts with ErrAudit.
	Record func(Row) error
}

// Result is what Detect found. Kind is the id of the first kind whose probe was
// answered with a 2xx, or "". Values are the lookup values that are usable.
// Outcomes are the lines to show: a failed lookup, and, when no kind won, one
// line per kind of answer. Ask is the key of each lookup whose value is missing
// and that a skipped kind needs: the form should ask the user for it.
//
// Answered lists, in recipe order, the kinds for which at least one probe got an
// answer that judges the token: a 2xx, a 401 or a 403 with no transport failure.
// A timeout, a refused address, a bad host, and any other status (404, 429,
// 5xx) say nothing about the token and do not count. An edit that finds no kind
// uses it to tell "the provider refused the new value" from "the provider could
// not be asked".
type Result struct {
	Kind     string
	Values   map[string]string
	Outcomes []Outcome
	Ask      []string
	Answered []string
}

func (d Detector) ready() error {
	if d.Client == nil {
		return errors.New("tokendetect: no client")
	}
	if d.Record == nil {
		return fmt.Errorf("%w: nothing to audit with", ErrAudit)
	}
	return nil
}

func (d Detector) record(row Row) error {
	if err := d.Record(row); err != nil {
		return fmt.Errorf("%w: %v", ErrAudit, err)
	}
	return nil
}

// Lookups fills each lookup's value: one already in fields is used when it fits
// the lookup's Match, else its key is asked for; a missing one is read from the
// provider (no secret is sent). A value that does not fit Match, whoever it
// came from, is never used.
func (d Detector) Lookups(ctx context.Context, r config.TokenRecipe, fields map[string]string) (values map[string]string, ask []string, out []Outcome, err error) {
	if err = d.ready(); err != nil {
		return nil, nil, nil, err
	}
	values = map[string]string{}
	for _, l := range r.Lookups {
		if v := strings.TrimSpace(fields[l.Key]); v != "" {
			if l.Accepts(v) {
				values[l.Key] = v
			} else {
				// No request was made, so the line has no Row. It never quotes v.
				ask = append(ask, l.Key)
				out = append(out, Outcome{Line: "the " + lookupNoun(l.Label) + " you entered does not look right"})
			}
			continue
		}
		v, o, err := d.lookup(ctx, r, l, fields)
		if o != nil {
			out = append(out, *o)
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if v == "" {
			ask = append(ask, l.Key)
			continue
		}
		values[l.Key] = v
	}
	return values, ask, out, nil
}

// lookup asks the host of the lookup's url field. It returns "" (and no
// outcome when no request was made) when the value could not be had.
func (d Detector) lookup(ctx context.Context, r config.TokenRecipe, l config.RecipeLookup, fields map[string]string) (string, *Outcome, error) {
	host, port, _, err := config.HTTPSBase(fields[l.Field])
	if err != nil || port != 0 {
		return "", nil, nil
	}
	name, ok := hostmatch.Normalize(host)
	if !ok || !hasSuffix(name, l.HostSuffixes) {
		return "", nil, nil
	}
	status, class, body := d.get(ctx, name, "https://"+name+l.Path, "", nil)
	row := Row{Step: "lookup", Host: name, Status: status, ErrClass: class}
	if err := d.record(row); err != nil {
		return "", nil, err
	}
	var v string
	if class == "" && status/100 == 2 {
		v = jsonString(body, l.JSON)
		if !l.Accepts(v) {
			v = ""
		}
	}
	o := Outcome{Row: row}
	if v == "" {
		o.Line = "could not read the " + lookupNoun(l.Label) + " from " + name + AdviceEnterIt
	}
	if err := ctx.Err(); err != nil {
		return "", &o, fmt.Errorf("tokendetect: %w", err)
	}
	return strings.TrimSpace(v), &o, nil
}

// Detect finds the kind of the token: the lookups run, then each kind's probes
// in recipe order, and the first 2xx answer wins. A kind that needs a lookup
// value that is missing is skipped without a request. providerLabel names the
// provider in the "refused" line.
func (d Detector) Detect(ctx context.Context, r config.TokenRecipe, providerLabel string, fields map[string]string, secret []byte) (Result, error) {
	values, _, outs, err := d.Lookups(ctx, r, fields)
	if err != nil {
		return Result{}, err
	}
	res := Result{Values: values}
	for _, o := range outs {
		if o.Line != "" {
			res.Outcomes = append(res.Outcomes, o)
		}
	}
	var tried []probed
	for _, k := range r.Kinds {
		if miss := missingLookups(k, values); len(miss) > 0 {
			for _, key := range miss {
				if !slices.Contains(res.Ask, key) {
					res.Ask = append(res.Ask, key)
				}
			}
			continue
		}
		allowed := allowedHosts(r, k, fields)
		for _, p := range k.Probes {
			user := strings.TrimSpace(fields[p.User])
			if user == "" {
				return Result{}, fmt.Errorf("tokendetect: the %q field is empty", p.User)
			}
			row := Row{Step: "probe", Kind: k.ID}
			target, host, ok := probeURL(r, p, values, fields, allowed)
			row.Host = host
			if !ok {
				row.ErrClass = "bad-host"
				if err := d.record(row); err != nil {
					return Result{}, err
				}
				tried = append(tried, probed{k, row})
				continue
			}
			row.Status, row.ErrClass, _ = d.get(ctx, host, target, user, secret)
			if err := d.record(row); err != nil {
				return Result{}, err
			}
			if row.ErrClass == "" && row.Status/100 == 2 {
				// A kind won: a failed lookup is no news, and nothing is to be
				// asked (a scoped kind is no longer in question).
				res.Kind = k.ID
				res.Answered = appendOnce(res.Answered, k.ID)
				res.Outcomes = nil
				res.Ask = nil
				return res, nil
			}
			if row.ErrClass == "" && (row.Status == http.StatusUnauthorized || row.Status == http.StatusForbidden) {
				res.Answered = appendOnce(res.Answered, k.ID)
			}
			tried = append(tried, probed{k, row})
			if err := ctx.Err(); err != nil {
				return Result{}, fmt.Errorf("tokendetect: %w", err)
			}
		}
	}
	res.Outcomes = append(res.Outcomes, summarise(providerLabel, tried)...)
	return res, nil
}

func appendOnce(list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	return append(list, id)
}

type probed struct {
	kind config.RecipeKind
	row  Row
}

// summarise says, in plain words, why no probe was answered with a 2xx: one
// line for the hosts that refused the credentials, then one per other kind of
// answer, in the order the probes were made.
func summarise(label string, tried []probed) []Outcome {
	var out []Outcome
	var refused, scoped []string
	refusedAt := -1
	seen := map[string]bool{}
	add := func(row Row, line string) {
		if !seen[line] {
			seen[line] = true
			out = append(out, Outcome{Row: row, Line: line})
		}
	}
	for _, t := range tried {
		row := t.row
		switch {
		case row.ErrClass == "bad-host":
			if row.Host == "" {
				add(row, "a check address was not one of this kind's hosts, so nothing was sent")
			} else {
				add(row, "did not check on "+row.Host+": it is not one of this kind's hosts")
			}
		case row.ErrClass != "":
			add(row, "could not reach "+row.Host+AdviceChooseKind)
		case row.Status == http.StatusUnauthorized:
			if refusedAt < 0 {
				refusedAt = len(out)
				out = append(out, Outcome{Row: row})
			}
			if !slices.Contains(refused, row.Host) {
				refused = append(refused, row.Host)
			}
			// The gateway may answer a missing scope with a 401 too.
			if t.kind.Scopes != "" {
				if s := t.kind.Label + ": " + t.kind.Scopes; !slices.Contains(scoped, s) {
					scoped = append(scoped, s)
				}
			}
		case row.Status == http.StatusForbidden:
			if t.kind.Scopes != "" {
				add(row, "the token is valid but lacks a read scope: add "+t.kind.Scopes)
			} else {
				add(row, "the token is valid but cannot read "+row.Host)
			}
		default:
			add(row, "could not check on "+row.Host+" (HTTP "+strconv.Itoa(row.Status)+")")
		}
	}
	if refusedAt >= 0 {
		line := label + " refused this email and token on " + strings.Join(refused, " and ")
		if len(scoped) > 0 {
			line += ", or the token lacks a read scope (" + strings.Join(scoped, "; ") + ")"
		}
		out[refusedAt].Line = line
	}
	return out
}

// get makes one GET and returns the status (0 when no response came), the
// class of the failure and the body, read up to maxBody. With a user, the
// secret goes in the Basic header. The body is the caller's to use or drop.
func (d Detector) get(ctx context.Context, host, target, user string, secret []byte) (int, string, []byte) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "bad-host", nil
	}
	if user != "" {
		req.SetBasicAuth(user, string(secret))
	}
	c := d.Client(host)
	defer c.CloseIdleConnections()
	// A backstop: whatever client we were given, a redirect is never followed
	// (it would carry the Authorization header on).
	noRedirect := *c
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return 0, classify(err), nil
	}
	defer func() {
		cancel() // first: a Close alone reads on past maxBody, to keep the connection (net/http since Go 1.27)
		resp.Body.Close()
	}()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return resp.StatusCode, "", body
}

// classify names a transport failure without quoting it (the error text could
// carry an address).
func classify(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, egress.ErrPrivateAddress):
		return "refused-address"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return "network"
}

// missingLookups lists the lookups a kind's probes and config rows use that
// have no usable value.
func missingLookups(k config.RecipeKind, values map[string]string) []string {
	var miss []string
	use := func(parts []config.RecipePart) {
		for _, p := range parts {
			if p.Lookup != "" && values[p.Lookup] == "" && !slices.Contains(miss, p.Lookup) {
				miss = append(miss, p.Lookup)
			}
		}
	}
	for _, c := range k.Config {
		use(c.Parts)
	}
	for _, p := range k.Probes {
		use(p.URL)
	}
	return miss
}

// allowedHosts are the hosts a kind's probes may reach: its fixed hosts and the
// hosts of the url fields it names.
func allowedHosts(r config.TokenRecipe, k config.RecipeKind, fields map[string]string) []string {
	var out []string
	for _, h := range k.Hosts {
		if n, ok := hostmatch.Normalize(h); ok {
			out = append(out, n)
		}
	}
	for _, key := range k.FieldHosts {
		if h, _, _, err := config.HTTPSBase(fields[key]); err == nil {
			if n, ok := hostmatch.Normalize(h); ok {
				out = append(out, n)
			}
		}
	}
	return out
}

// probeURL builds a probe's URL from its parts and checks it: https, port 443,
// no credentials, no fragment, and a host the kind may reach. It returns the
// URL to request and its host; ok is false, and nothing is to be sent, when a
// check fails (host is then what was found, "" if the URL did not parse).
func probeURL(r config.TokenRecipe, p config.RecipeProbe, values, fields map[string]string, allowed []string) (target, host string, ok bool) {
	var b strings.Builder
	for _, part := range p.URL {
		switch {
		case part.Field != "":
			v, ok := fieldText(r, part.Field, fields)
			if !ok {
				return "", "", false
			}
			b.WriteString(v)
		case part.Lookup != "":
			b.WriteString(values[part.Lookup])
		default:
			b.WriteString(part.Text)
		}
	}
	u, err := url.Parse(b.String())
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.Hostname() == "" {
		return "", "", false
	}
	name, nok := hostmatch.Normalize(u.Hostname())
	if !nok {
		return "", "", false
	}
	if port := u.Port(); port != "" && port != "443" || !slices.Contains(allowed, name) {
		return "", name, false
	}
	u.Host = name
	return u.String(), name, true
}

// fieldText is a field's value as BuildRecipe reads it: a url field in its
// normalised form (https, lower-case host, no trailing slash), others trimmed.
func fieldText(r config.TokenRecipe, key string, fields map[string]string) (string, bool) {
	i := slices.IndexFunc(r.Fields, func(f config.RecipeField) bool { return f.Key == key })
	if i >= 0 && r.Fields[i].Kind == config.RecipeURL {
		_, _, base, err := config.HTTPSBase(fields[key])
		return base, err == nil
	}
	return strings.TrimSpace(fields[key]), true
}

func hasSuffix(host string, suffixes []string) bool {
	for _, s := range suffixes {
		if len(host) > len(s) && strings.HasSuffix(host, s) {
			return true
		}
	}
	return false
}

// jsonString is the string at the top-level key of a JSON object, or "".
func jsonString(body []byte, key string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	var s string
	if json.Unmarshal(m[key], &s) != nil {
		return ""
	}
	return s
}

// lookupNoun is a lookup's label up to its parenthesis.
func lookupNoun(label string) string {
	if i := strings.Index(label, " ("); i > 0 {
		return label[:i]
	}
	return label
}

// PrefixWarnings returns the warning of each recipe warning whose prefix the
// secret, with surrounding space ignored, starts with. It sends nothing and
// never refuses or changes the value.
func PrefixWarnings(r config.TokenRecipe, secret []byte) []string {
	var out []string
	for _, i := range warnedAt(r, secret) {
		out = append(out, r.Warnings[i].Warning)
	}
	return out
}

// WarnedPrefixes returns the prefix of each recipe warning that PrefixWarnings
// would return, in the same order. A prefix is the recipe's own public text,
// never part of the secret beyond what the recipe names, so it may be audited.
func WarnedPrefixes(r config.TokenRecipe, secret []byte) []string {
	var out []string
	for _, i := range warnedAt(r, secret) {
		out = append(out, r.Warnings[i].Prefix)
	}
	return out
}

func warnedAt(r config.TokenRecipe, secret []byte) []int {
	s := strings.TrimSpace(string(secret))
	var out []int
	for i, w := range r.Warnings {
		if strings.HasPrefix(s, w.Prefix) {
			out = append(out, i)
		}
	}
	return out
}
