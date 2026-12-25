package web

import (
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/tokendetect"
)

// These routes are the first the web has that accept secret values. A value
// decodes as secretBytes, is never echoed (no response, error, log line or
// audit detail carries one: errors name entries and ids only), is stored with
// secretstore.Set and nowhere else, and is zeroed when the request ends.

const (
	credTokensPrefix = "/api/credentials/tokens"
	credAppsPrefix   = "/api/credentials/github-apps"
	storeValuesPath  = "/api/store/values/"
)

// tokenRouteWords are the path words under /api/credentials/tokens; an entry
// named like one could not be edited or deleted by name.
var tokenRouteWords = []string{"from-template"}

// zeroAll zeroes every buffer in vs.
func zeroAll(vs ...[]byte) {
	for _, v := range vs {
		zero(v)
	}
}

// valueCheck refuses a value that is empty (400) or over the store's limit
// (413) before anything is written, so a refused request leaves no entry and no
// orphan value behind.
func valueCheck(w http.ResponseWriter, v []byte) bool {
	switch {
	case len(v) == 0:
		writeErr(w, http.StatusBadRequest, "the value is empty")
	case len(v) > secretstore.MaxValueBytes:
		writeErrCode(w, http.StatusRequestEntityTooLarge, "the value is larger than 64 KiB", "too_large")
	default:
		return true
	}
	return false
}

// handleCredTemplates is GET /api/credentials/templates.
func (s *Server) handleCredTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !credGate(w, r, false) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": credtemplates.All()})
}

// handleCredTokens serves /api/credentials/tokens and everything under it.
func (s *Server) handleCredTokens(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, credTokensPrefix)
	var allow []string
	var h func()
	switch rest {
	case "":
		allow, h = []string{http.MethodPost}, func() { s.credTokenSave(w, r, "", true) }
	case "/from-template":
		allow, h = []string{http.MethodPost}, func() { s.credTokenFromTemplate(w, r) }
	default:
		name := strings.TrimPrefix(rest, "/")
		if !strings.HasPrefix(rest, "/") || strings.Contains(name, "/") || name == "" {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		allow, h = []string{http.MethodPut, http.MethodDelete}, func() {
			if !credNameRe.MatchString(name) {
				writeErr(w, http.StatusBadRequest, "invalid name")
				return
			}
			if r.Method == http.MethodPut {
				s.credTokenSave(w, r, name, false)
				return
			}
			if err := s.Creds.Delete(credfile.KindToken, name); err != nil {
				writeCredErr(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	if !slices.Contains(allow, r.Method) {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !credGate(w, r, true) {
		return
	}
	h()
}

// tokenSaveReq is the body of a token create or replace by hand (the
// "other"/advanced path). Value is a pointer so that "" (an error) and absent
// (keep the current reference, or use the entry's own file reference) differ.
type tokenSaveReq struct {
	Entry config.StaticToken `json:"entry"`
	Value *secretBytes       `json:"value"`
}

func (s *Server) credTokenSave(w http.ResponseWriter, r *http.Request, name string, create bool) {
	var req tokenSaveReq
	defer func() {
		if req.Value != nil {
			zero(*req.Value)
		}
	}()
	if !decodeCredJSONMax(w, r, &req, credValueBodyMax) {
		return
	}
	entry := req.Entry
	if create && entry.Kind != "" {
		// The kind is set by CuliBox from a shipped recipe, never by a client
		// (#460): on a hand-made token it means nothing and would put the
		// credentials file at version 2. An edit is checked in PutTokens.
		writeErr(w, http.StatusBadRequest, errKindIsServerSet.Error())
		return
	}
	if !create {
		if entry.Name == "" {
			entry.Name = name
		}
		if entry.Name != name {
			writeErr(w, http.StatusBadRequest, "the name in the body must match the URL")
			return
		}
	}
	if slices.Contains(tokenRouteWords, entry.Name) {
		writeErr(w, http.StatusBadRequest, "that name is reserved")
		return
	}
	values := map[string][]byte{}
	if req.Value != nil {
		if !valueCheck(w, *req.Value) {
			return
		}
		values[entry.Name] = *req.Value
	}
	var extra map[string]any
	var warned []string
	if !create && req.Value != nil {
		var done bool
		if done, extra, warned = s.editRecipeValue(w, r, entry, *req.Value); done {
			return
		}
	}
	if err := s.Creds.PutTokens([]config.StaticToken{entry}, values, create); err != nil {
		writeCredErr(w, err)
		return
	}
	s.auditWarned(entry.Name, warned)
	writeSavedWith(w, create, extra, entry.Name)
}

func writeSaved(w http.ResponseWriter, create bool, names ...string) {
	writeSavedWith(w, create, nil, names...)
}

// writeSavedWith is writeSaved plus the extra keys of a token made from a
// recipe: "warnings" and "kind" (#460).
func writeSavedWith(w http.ResponseWriter, create bool, extra map[string]any, names ...string) {
	code := http.StatusOK
	if create {
		code = http.StatusCreated
	}
	body := map[string]any{"names": names}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, code, body)
}

// fromTemplateReq is the body of a token created from a catalog template, or
// from a Library entry's token recipe (Entry, in place of Template). Values has
// one entry per secret the template needs, in the template's order.
type fromTemplateReq struct {
	Template string            `json:"template"`
	Entry    string            `json:"entry"`
	Name     string            `json:"name"`
	Label    string            `json:"label"`
	Prod     bool              `json:"prod"`
	Fields   map[string]string `json:"fields"`
	Values   []secretBytes     `json:"values"`
}

func (s *Server) credTokenFromTemplate(w http.ResponseWriter, r *http.Request) {
	var req fromTemplateReq
	defer func() {
		for _, v := range req.Values {
			zero(v)
		}
	}()
	if !decodeCredJSONMax(w, r, &req, credValueBodyMax) {
		return
	}
	if slices.Contains(tokenRouteWords, req.Name) {
		writeErr(w, http.StatusBadRequest, "that name is reserved")
		return
	}
	if (req.Template == "") == (req.Entry == "") {
		writeErr(w, http.StatusBadRequest, "give either a template or a library entry")
		return
	}
	rc, err := s.recipeOf(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	fields := req.Fields
	var warnings, warned []string
	var kindID string
	if rc != nil {
		if len(rc.recipe.Kinds) > 0 {
			// Before any lookup or probe: a name that cannot be saved (malformed,
			// taken, a seed) must not cost the provider a request.
			if err := s.Creds.CheckNewTokenName(req.Name); err != nil {
				writeCredErr(w, err)
				return
			}
		}
		var ok bool
		if fields, kindID, ok = s.kindStep(w, r, req, rc); !ok {
			return
		}
		if len(req.Values) == 1 {
			warnings = tokendetect.PrefixWarnings(rc.recipe, req.Values[0])
			warned = tokendetect.WarnedPrefixes(rc.recipe, req.Values[0])
		}
	}
	var entries []config.StaticToken
	switch {
	case rc != nil:
		entries, err = credtemplates.BuildRecipe(rc.recipe, rc.provider, rc.label, rc.tile, req.Name, req.Label, req.Prod, fields)
	default:
		entries, err = credtemplates.Build(req.Template, req.Name, req.Label, req.Prod, req.Fields)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Values) != len(entries) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("this template needs %d value(s), got %d", len(entries), len(req.Values)))
		return
	}
	values := map[string][]byte{}
	for i, e := range entries {
		if !valueCheck(w, req.Values[i]) {
			return
		}
		values[e.Name] = req.Values[i]
	}
	if err := s.Creds.PutTokens(entries, values, true); err != nil {
		writeCredErr(w, err)
		return
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name
	}
	s.auditWarned(names[0], warned)
	extra := map[string]any{}
	if len(warnings) > 0 {
		extra["warnings"] = warnings
	}
	if kindID != "" {
		extra["kind"] = kindID
	}
	writeSavedWith(w, true, extra, names...)
}

// recipeUse is a token recipe with what BuildRecipe takes besides it.
type recipeUse struct {
	recipe          config.TokenRecipe
	provider, label string
	tile            string // the Credentials tile id recorded as the token's Template, or ""
}

// recipeOf is the recipe a create from a Library entry or a recipe tile uses,
// or nil when the request is for another template (which has no recipe). An
// entry that cannot make a token is an error.
func (s *Server) recipeOf(req fromTemplateReq) (*recipeUse, error) {
	if req.Entry == "" {
		sr, ok := library.ShippedRecipes()[req.Template]
		if !ok {
			return nil, nil
		}
		return &recipeUse{recipe: sr.Recipe, provider: sr.Provider, label: sr.Label, tile: req.Template}, nil
	}
	if s.Library == nil {
		return nil, errors.New("the library is not available")
	}
	for _, e := range s.Library.List() {
		if e.Kind != library.KindMCP || e.Name != req.Entry {
			continue
		}
		if e.Needs.Recipe == nil || e.Needs.Provider == "" {
			return nil, fmt.Errorf("%q does not make a token here", req.Entry)
		}
		return &recipeUse{recipe: *e.Needs.Recipe, provider: e.Needs.Provider, label: e.Needs.ProviderLabel,
			tile: credtemplates.TileID(e.Name, e.Needs.Provider)}, nil
	}
	return nil, fmt.Errorf("%q is not in the library", req.Entry)
}

// kindStep settles the kind of a token made from a recipe with kinds, before
// BuildRecipe runs. It returns the fields to build with (kind and lookup values
// filled in) and the kind id; ok is false once it has answered.
//
// Kind "" or "detect": every field but the lookups is checked first (a missing
// email is the usual 400, with no request made), then tokendetect looks up the
// values and probes each kind with the value exactly as it will be stored (the
// store keeps the bytes as sent: valueCheck only refuses empty and oversize).
// No kind answering is 422 and nothing is saved. A chosen kind: only the lookup
// values it uses that are missing are looked up (the token is not sent); one
// still missing, or typed and not fitting, is BuildRecipe's 400 on that key.
func (s *Server) kindStep(w http.ResponseWriter, r *http.Request, req fromTemplateReq, rc *recipeUse) (map[string]string, string, bool) {
	if len(rc.recipe.Kinds) == 0 {
		return req.Fields, "", true
	}
	fields := maps.Clone(req.Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	id := strings.TrimSpace(fields[config.RecipeKindKey])
	if id != "" && id != config.RecipeKindDetect {
		if k, ok := rc.recipe.Kind(id); ok {
			if !s.fillLookups(w, r, req.Name, rc, k, fields) {
				return nil, "", false
			}
		}
		return fields, id, true
	}

	// Detect. The values are checked before anything is sent.
	if len(req.Values) != 1 {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("this template needs 1 value(s), got %d", len(req.Values)))
		return nil, "", false
	}
	if !valueCheck(w, req.Values[0]) {
		return nil, "", false
	}
	probe := maps.Clone(fields)
	probe[config.RecipeKindKey] = rc.recipe.Kinds[0].ID
	if _, err := credtemplates.BuildRecipe(rc.recipe, rc.provider, rc.label, rc.tile, req.Name, req.Label, req.Prod, probe); err != nil {
		var fe *config.FieldError
		// A lookup value is what detection is for.
		if !errors.As(err, &fe) || !slices.ContainsFunc(rc.recipe.Lookups, func(l config.RecipeLookup) bool { return l.Key == fe.Path }) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return nil, "", false
		}
	}
	d, ok := s.detector(w, req.Name)
	if !ok {
		return nil, "", false
	}
	res, err := d.Detect(r.Context(), rc.recipe, rc.label, fields, req.Values[0])
	if err != nil {
		s.detectFailed(w, err)
		return nil, "", false
	}
	if res.Kind == "" {
		writeNoKind(w, res)
		return nil, "", false
	}
	fields[config.RecipeKindKey] = res.Kind
	for k, v := range res.Values {
		fields[k] = v
	}
	return fields, res.Kind, true
}

// writeNoKind answers a detection that found no kind: 422 with the first
// outcome line as the error and every line (and the lookup values to ask for)
// under "detect". The value and the provider's bodies are never in it.
func writeNoKind(w http.ResponseWriter, res tokendetect.Result) {
	writeNoKindReply(w, res, false)
}

// writeNoKindReply is writeNoKind; for an edit it first strips the advice only a
// create form can act on (choose a kind, enter a value), and says so with
// detect.other_kind so the form can give the edit's own way out.
func writeNoKindReply(w http.ResponseWriter, res tokendetect.Result, edit bool) {
	lines := outcomeLines(res)
	first := "could not tell which kind of token this is" + tokendetect.AdviceChooseKind
	stripped := false
	if edit {
		first, _ = tokendetect.StripAdvice(first)
		for i, l := range lines {
			var cut bool
			if lines[i], cut = tokendetect.StripAdvice(l); cut {
				stripped = true
			}
		}
	}
	if len(lines) > 0 {
		first = lines[0]
	}
	det := map[string]any{"outcomes": lines}
	if len(res.Ask) > 0 {
		det["ask"] = res.Ask
	}
	if stripped {
		det["other_kind"] = true
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": first, "detect": det})
}

// outcomeLines are the non-empty lines of a detection's outcomes, never nil.
func outcomeLines(res tokendetect.Result) []string {
	lines := []string{}
	for _, o := range res.Outcomes {
		if o.Line != "" {
			lines = append(lines, o.Line)
		}
	}
	return lines
}

// uncheckedLine is the one line an edit that was saved without a check shows:
// the hosts that gave no answer about the token (a probe that failed to connect
// or came back with a status other than 2xx, 401 or 403), then the kind it is
// saved as. It carries none of detection's advice (choose a kind, enter a Cloud
// ID): an edit form has no such control. Outcomes dedupe by line, so a row may
// carry another kind's id; only its host is used.
func uncheckedLine(res tokendetect.Result, kindLabel string) string {
	var hosts []string
	for _, o := range res.Outcomes {
		if o.Step != "probe" || o.Host == "" || slices.Contains(hosts, o.Host) {
			continue
		}
		if o.ErrClass == "" && (o.Status/100 == 2 || o.Status == http.StatusUnauthorized || o.Status == http.StatusForbidden) {
			continue
		}
		hosts = append(hosts, o.Host)
	}
	on := ""
	if len(hosts) > 0 {
		on = " on " + strings.Join(hosts, " and ")
	}
	return "Could not check the new value" + on + "; it is saved as a " + kindLabel + " like before."
}

// probeFields are the fields a recipe's probes use (a URL part or the user), in
// order of first use: what an edit must be able to recover to detect.
func probeFields(r config.TokenRecipe) []string {
	var out []string
	add := func(k string) {
		if k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	for _, k := range r.Kinds {
		for _, p := range k.Probes {
			for _, part := range p.URL {
				add(part.Field)
			}
			add(p.User)
		}
	}
	return out
}

// editRecipeValue is the part of replacing a token's value (PUT with a value)
// that is about its recipe (#460). done is true once it has answered. extra is
// what a save adds to its reply (prefix warnings); warned are the prefixes of
// those warnings, for the audit once the save has succeeded.
//
// Only a token made from a shipped recipe is looked at. A recipe with kinds
// re-runs detection with the new value, but only when every field the probes
// use can be recovered from the token (a token made before recipes has no site
// or email on record and is edited as before, with no request). Nothing is sent
// before the edit passes PutTokens' own rule (a client cannot change the
// provider fields or the kind). The kind it finds:
//   - the token's own: not done, the save goes on as today;
//   - another: the entry is rebuilt from the recipe with the new kind and saved
//     through ReplaceRecipeToken, the reply says so;
//   - none, and the provider answered about the token on the token's own kind
//     (refused, or short of a scope): 422 as on create, the old value and entry
//     are kept;
//   - none, and nothing the provider said judges the token (unreachable, a
//     private address, a 5xx): not done, saved under the token's kind without a
//     check; the reply carries "unchecked", one line naming the hosts that gave
//     no answer.
func (s *Server) editRecipeValue(w http.ResponseWriter, r *http.Request, entry config.StaticToken, value []byte) (done bool, extra map[string]any, warned []string) {
	old, ok := s.Creds.TokenEntry(entry.Name)
	if !ok || old.Template == "" {
		return false, nil, nil
	}
	sr, ok := library.ShippedRecipes()[old.Template]
	if !ok || sr.Provider != old.Provider {
		return false, nil, nil
	}
	if err := checkTokenEdit(&old, entry); err != nil {
		writeCredErr(w, err)
		return true, nil, nil
	}
	if warn := tokendetect.PrefixWarnings(sr.Recipe, value); len(warn) > 0 {
		extra = map[string]any{"warnings": warn}
		warned = tokendetect.WarnedPrefixes(sr.Recipe, value)
	}
	oldKind, ok := sr.Recipe.Kind(old.Kind)
	if !ok {
		return false, extra, warned // no kinds, or a kind this recipe no longer knows
	}
	fields := credtemplates.RecoverFields(sr.Recipe, old)
	for _, key := range probeFields(sr.Recipe) {
		if strings.TrimSpace(fields[key]) == "" {
			return false, extra, warned
		}
	}
	delete(fields, config.RecipeKindKey)

	d, ok := s.detector(w, old.Name)
	if !ok {
		return true, nil, nil
	}
	res, err := d.Detect(r.Context(), sr.Recipe, sr.Label, fields, value)
	if err != nil {
		s.detectFailed(w, err)
		return true, nil, nil
	}
	if res.Kind == "" {
		if slices.Contains(res.Answered, oldKind.ID) {
			// The provider judged the token on its own kind's probe: refused or
			// short of a scope. The old value stays.
			writeNoKindReply(w, res, true)
			return true, nil, nil
		}
		// Nothing the provider said judges the token (unreachable, a private
		// address, an outage): rotation is not held hostage to the check. The
		// new value is saved under the stored kind, as a same-kind win would,
		// and the reply says it was not checked.
		if extra == nil {
			extra = map[string]any{}
		}
		extra["unchecked"] = []string{uncheckedLine(res, oldKind.Label)}
		return false, extra, warned
	}
	if res.Kind == oldKind.ID {
		return false, extra, warned
	}
	fields[config.RecipeKindKey] = res.Kind
	for k, v := range res.Values {
		fields[k] = v
	}
	built, err := credtemplates.BuildRecipe(sr.Recipe, sr.Provider, sr.Label, old.Template, old.Name, entry.Label, entry.Prod, fields)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return true, nil, nil
	}
	built[0].Description = entry.Description
	if err := s.Creds.ReplaceRecipeToken(old, built[0], value); err != nil {
		writeCredErr(w, err)
		return true, nil, nil
	}
	newKind, _ := sr.Recipe.Kind(res.Kind)
	if extra == nil {
		extra = map[string]any{}
	}
	extra["kind_changed"] = oldKind.Label + " → " + newKind.Label
	s.auditWarned(old.Name, warned)
	writeSavedWith(w, false, extra, old.Name)
	return true, nil, nil
}

// fillLookups reads the lookup values the chosen kind's config uses and that
// the form left empty, from the provider (no token is sent). A value it cannot
// read stays empty, and BuildRecipe refuses it on its key.
func (s *Server) fillLookups(w http.ResponseWriter, r *http.Request, name string, rc *recipeUse, k config.RecipeKind, fields map[string]string) bool {
	var need []config.RecipeLookup
	for _, l := range rc.recipe.Lookups {
		used := slices.ContainsFunc(k.Config, func(c config.RecipeKindConfig) bool {
			return slices.ContainsFunc(c.Parts, func(p config.RecipePart) bool { return p.Lookup == l.Key })
		})
		if used && strings.TrimSpace(fields[l.Key]) == "" {
			need = append(need, l)
		}
	}
	if len(need) == 0 {
		return true
	}
	d, ok := s.detector(w, name)
	if !ok {
		return false
	}
	only := rc.recipe
	only.Lookups = need
	values, _, _, err := d.Lookups(r.Context(), only, fields)
	if err != nil {
		s.detectFailed(w, err)
		return false
	}
	for _, l := range need {
		if v := values[l.Key]; v != "" {
			fields[l.Key] = v
		}
	}
	return true
}

// detector is the Server's Detector with every request audited under the
// token's name. A Detector with no client answers 500.
func (s *Server) detector(w http.ResponseWriter, name string) (tokendetect.Detector, bool) {
	d := s.TokenDetect
	if d.Client == nil {
		log.Printf("credentials: token detection has no client")
		writeErr(w, http.StatusInternalServerError, "could not check the token kind")
		return d, false
	}
	d.Record = func(row tokendetect.Row) error {
		if s.CredAudit == nil {
			return errors.New("no audit recorder is wired")
		}
		res := row.ErrClass
		if res == "" {
			res = strconv.Itoa(row.Status)
		}
		return s.CredAudit.RecordCred(broker.CredEvent{Action: broker.CredDetected, Kind: credfile.KindToken, Name: name,
			Actor: storeActor, Detail: fmt.Sprintf("%s kind=%s host=%s %s", row.Step, row.Kind, row.Host, res)})
	}
	return d, true
}

// auditWarned records one row for each prefix warning a saved token earned
// (#460 spec 5.7: warnings shown are counted from the audit). It is called after
// the save succeeded, so a refused save counts nothing. Detail carries the
// recipe's public prefix, never the value. The token is already saved: a row
// that cannot be written is logged (without the value) and the request goes on.
func (s *Server) auditWarned(name string, prefixes []string) {
	for _, p := range prefixes {
		if s.CredAudit == nil {
			log.Printf("credentials: no audit recorder is wired; a token warning was not recorded")
			return
		}
		err := s.CredAudit.RecordCred(broker.CredEvent{Action: broker.CredDetected, Kind: credfile.KindToken, Name: name,
			Actor: storeActor, Detail: "warning prefix=" + p})
		if err != nil {
			log.Printf("credentials: audit of a token warning: %v", err)
		}
	}
}

// detectFailed answers a detection that could not finish: nothing was saved.
// The error text is logged without the value (tokendetect never puts one in).
func (s *Server) detectFailed(w http.ResponseWriter, err error) {
	log.Printf("credentials: token detection: %v", err)
	if errors.Is(err, tokendetect.ErrAudit) {
		writeErr(w, http.StatusInternalServerError, ErrCredPersist.Error())
		return
	}
	writeErr(w, http.StatusInternalServerError, "could not check the token kind")
}

// handleCredGitHubApps serves /api/credentials/github-apps and {name} under it.
func (s *Server) handleCredGitHubApps(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, credAppsPrefix)
	name := strings.TrimPrefix(rest, "/")
	var allow []string
	repos := false
	switch {
	case rest == "":
		allow = []string{http.MethodPost}
	case isAppReposPath(rest):
		repos = true
		name = strings.TrimSuffix(name, "/repos")
		allow = []string{http.MethodPost}
	case !strings.HasPrefix(rest, "/") || strings.Contains(name, "/") || name == "":
		writeErr(w, http.StatusNotFound, "not found")
		return
	default:
		allow = []string{http.MethodPut, http.MethodDelete}
	}
	if !slices.Contains(allow, r.Method) {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !credGate(w, r, true) {
		return
	}
	if repos {
		s.credAppRepos(w, r, name)
		return
	}
	switch r.Method {
	case http.MethodPost:
		s.credAppSave(w, r, "", true)
	case http.MethodPut:
		s.credAppSave(w, r, name, false)
	default:
		if err := s.Creds.Delete(credfile.KindGitHubApp, name); err != nil {
			writeCredErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// isAppReposPath says rest is "/{name}/repos" with one path segment for name
// (an App itself named "repos" is "/repos", not this route).
func isAppReposPath(rest string) bool {
	name, ok := strings.CutSuffix(strings.TrimPrefix(rest, "/"), "/repos")
	return strings.HasPrefix(rest, "/") && ok && name != "" && !strings.Contains(name, "/")
}

type appSaveReq struct {
	App             config.GitHubApp `json:"app"`
	PrivateKeyValue *secretBytes     `json:"private_key_value"`
}

func (s *Server) credAppSave(w http.ResponseWriter, r *http.Request, name string, create bool) {
	var req appSaveReq
	defer func() {
		if req.PrivateKeyValue != nil {
			zero(*req.PrivateKeyValue)
		}
	}()
	if !decodeCredJSONMax(w, r, &req, credValueBodyMax) {
		return
	}
	app := req.App
	if !create {
		if app.Name == "" {
			app.Name = name
		}
		if app.Name != name {
			writeErr(w, http.StatusBadRequest, "the name in the body must match the URL")
			return
		}
	}
	var key []byte
	if req.PrivateKeyValue != nil {
		if !valueCheck(w, *req.PrivateKeyValue) {
			return
		}
		key = *req.PrivateKeyValue
	}
	if err := s.Creds.PutGitHubApp(app, key, create); err != nil {
		writeCredErr(w, err)
		return
	}
	writeSaved(w, create, app.Name)
}

// handleStoreValue is PUT and DELETE /api/store/values/{id}: set, replace or
// delete one stored value. Set and Remove work while the store is locked.
func (s *Server) handleStoreValue(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, storeValuesPath)
	if id == "" || strings.Contains(id, "/") {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "PUT, DELETE")
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !storeBrowserOnly(w, r, "changing values in") {
		return
	}
	if !secretstore.ValidID(id) {
		writeErr(w, http.StatusBadRequest, secretstore.ErrBadID.Error())
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.Creds.RemoveValue(id); err != nil {
			writeCredErr(w, err)
			return
		}
		s.storeValueChanged(id)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	value, done, ok := readStoreValue(w, r)
	defer done()
	if !ok {
		return
	}
	if err := s.Creds.SetValue(id, value); err != nil {
		writeCredErr(w, err)
		return
	}
	s.storeValueChanged(id)
	w.WriteHeader(http.StatusNoContent)
}

// readStoreValue reads and checks the {"value"} body of a PUT that saves a
// stored value. ok=false: the answer is written. The caller defers done, which
// zeroes the value.
func readStoreValue(w http.ResponseWriter, r *http.Request) (value []byte, done func(), ok bool) {
	var req struct {
		Value *secretBytes `json:"value"`
	}
	done = func() {
		if req.Value != nil {
			zero(*req.Value)
		}
	}
	if !decodeCredJSONMax(w, r, &req, credValueBodyMax) {
		return nil, done, false
	}
	if req.Value == nil {
		writeErr(w, http.StatusBadRequest, "the value is empty")
		return nil, done, false
	}
	if !valueCheck(w, *req.Value) {
		return nil, done, false
	}
	return *req.Value, done, true
}

// keychainRefusedLine is the line for a store init the macOS Keychain refused (secretstore.ErrKeychainWrite): a serve with no GUI
// session cannot write it, one started from the logged-in session (or the LaunchAgent) can.
const keychainRefusedLine = "The macOS Keychain refused to save the store key, so the store was not created. A CuliBox started from Terminal on the Mac's own logged-in desktop, or by CuliBox's LaunchAgent, can write it: restart it that way and try again."

// handleStoreInit is POST /api/store/init {"passphrase"?}: create the encrypted
// store from the web. Once a store exists the launcher's SeccompGate refuses
// every boxed spawn on a host where Docker's seccomp profile is off, so init
// runs the same probe first and refuses there. On Linux the store is left
// locked by Init, so the passphrase just typed unlocks it with the default TTL.
func (s *Server) handleStoreInit(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !storeBrowserOnly(w, r, "creating") {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, storeBodyMax))
	defer zero(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	var req struct {
		Passphrase secretBytes `json:"passphrase"`
	}
	defer func() { zero(req.Passphrase) }()
	if len(strings.TrimSpace(string(raw))) > 0 {
		if !decodeBytesStrict(raw, &req) {
			writeErr(w, http.StatusBadRequest, "invalid request")
			return
		}
	}

	st := s.Store.Status()
	if st.Initialized {
		writeErrCode(w, http.StatusConflict, "the store already exists", "exists")
		return
	}
	if s.SeccompProbe != nil {
		on, err := s.SeccompProbe()
		switch {
		case errors.Is(err, box.ErrDockerDesktop):
			writeErrCode(w, http.StatusConflict, "The store was not created: "+box.ReasonDockerDesktop+". "+box.FixDockerDesktop, "seccomp_off")
			return
		case err != nil:
			log.Printf("store init: seccomp probe: %v", err)
			writeErrCode(w, http.StatusConflict, "Could not check whether Docker seccomp is on, so the store was not created. Try again in a moment.", "seccomp_unknown")
			return
		case !on:
			writeErrCode(w, http.StatusConflict, "Docker seccomp is off on this host. Turn it on before creating the store, or every boxed session will be refused.", "seccomp_off")
			return
		}
	}
	if st.PassphraseMode && utf8.RuneCount(req.Passphrase) < secretstore.MinPassphraseChars {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("the passphrase must be at least %d characters", secretstore.MinPassphraseChars))
		return
	}
	switch err := s.Store.Init(req.Passphrase, storeActor); {
	case err == nil:
	case errors.Is(err, secretstore.ErrExists):
		writeErrCode(w, http.StatusConflict, "the store already exists", "exists")
		return
	case errors.Is(err, secretstore.ErrKeychainWrite):
		// macOS only (the darwin keeper is the one that returns it). Usually a serve with no GUI session, such as one started over SSH.
		log.Printf("store init: %v", err)
		writeErrCode(w, http.StatusInternalServerError, keychainRefusedLine, "keychain_write")
		return
	default:
		// The error text is not shown: it can name a path.
		log.Printf("store init: %v", err)
		writeErr(w, http.StatusInternalServerError, "could not create the store")
		return
	}
	unlocked := !st.PassphraseMode
	if st.PassphraseMode {
		if err := s.Store.Unlock(req.Passphrase, s.StoreUnlockTTL, storeActor); err != nil {
			log.Printf("store init: unlock after init: %v", err)
		} else {
			unlocked = true
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"initialized": true, "unlocked": unlocked})
}
