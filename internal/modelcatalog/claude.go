package modelcatalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
)

const (
	// DefaultModelsBaseURL is the provider's API, asked for the models list.
	DefaultModelsBaseURL = "https://api.anthropic.com"
	// modelsAPIVersion is the API version header the list is asked with.
	modelsAPIVersion = "2023-06-01"
	// maxModelPages is the most pages one check reads, of modelsPageLimit each.
	maxModelPages   = 5
	modelsPageLimit = 100
	// maxModelsBody caps what is read of one page; a page over it is not a list.
	maxModelsBody = 1 << 20
)

// modelsPage is the part of one answer that is kept: the page's models and the
// paging fields. Every other field of the answer is dropped on decode.
type modelsPage struct {
	Data []struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		CreatedAt   string `json:"created_at"`
	} `json:"data"`
	HasMore bool   `json:"has_more"`
	LastID  string `json:"last_id"`
}

// CheckModels asks the provider for the models the named account's token can see
// and returns the models section it learned. The token comes from k.Token and is
// only ever put in the request's Authorization header: it is in no error, no
// returned value and no log. On any failure it returns prev's list with the new
// CheckedAt and a class: no_account_token or store_locked (Token had none to give;
// no request is made), unreachable (no HTTP answer at all: a dial, timeout, TLS or
// proxy failure), refused (401, 403), bad_answer (any other status, a redirect it
// does not follow, a body over 1 MiB, one that is not the list, a list with no
// valid model in it, or more pages than the five it reads). The error itself is
// dropped on purpose: it carries the address.
func (k Checker) CheckModels(ctx context.Context, prev Models) Models {
	now := k.now().UTC()
	fail := func(class string) Models {
		return Models{CheckedAt: now, State: class, Models: prev.Models}
	}
	if k.Token == nil {
		return fail(ClassNoAccountToken)
	}
	token, class := k.Token()
	if token == "" {
		if class != ClassStoreLocked {
			class = ClassNoAccountToken
		}
		return fail(class)
	}
	client := http.DefaultClient
	if k.Client != nil {
		client = k.Client
	}
	cl := *client
	cl.Jar = nil
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := strings.TrimRight(k.ModelsBaseURL, "/")
	if base == "" {
		base = DefaultModelsBaseURL
	}
	limit := k.timeout
	if limit <= 0 {
		limit = requestTimeout
	}

	var got []Model
	seen := map[string]bool{}
	after := ""
	for page := 0; page < maxModelPages; page++ {
		q := url.Values{"limit": {strconv.Itoa(modelsPageLimit)}}
		if after != "" {
			q.Set("after_id", after)
		}
		p, class := k.fetchModelsPage(ctx, &cl, base+"/v1/models?"+q.Encode(), token, limit)
		if class != "" {
			return fail(class)
		}
		for _, d := range p.Data {
			if !config.ValidModelID(d.ID) || seen[d.ID] {
				continue
			}
			seen[d.ID] = true
			m := Model{ID: d.ID, Label: d.DisplayName}
			if t, err := time.Parse(time.RFC3339, d.CreatedAt); err == nil {
				m.Created = t.UTC()
			}
			got = append(got, m)
		}
		if !p.HasMore {
			if len(got) == 0 {
				return fail(ClassBadAnswer)
			}
			sort.SliceStable(got, func(i, j int) bool {
				if !got[i].Created.Equal(got[j].Created) {
					return got[i].Created.After(got[j].Created)
				}
				return got[i].ID < got[j].ID
			})
			return Models{CheckedAt: now, State: ClassOK, Models: got}
		}
		if p.LastID == "" || p.LastID == after {
			return fail(ClassBadAnswer)
		}
		after = p.LastID
	}
	// Still more after the last page this check reads: the list cannot be shown whole.
	return fail(ClassBadAnswer)
}

// fetchModelsPage reads one page. A non-empty class is the failure to store.
func (k Checker) fetchModelsPage(ctx context.Context, cl *http.Client, target, token string, limit time.Duration) (modelsPage, string) {
	var p modelsPage
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return p, ClassBadAnswer
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", modelsAPIVersion)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := cl.Do(req)
	if err != nil {
		// The error is a *url.Error that repeats the address and may repeat more:
		// it is dropped, only the fact that there was no answer is kept.
		return p, ClassUnreachable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return p, ClassRefused
	case resp.StatusCode != http.StatusOK:
		return p, ClassBadAnswer
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsBody+1))
	if err != nil || len(body) > maxModelsBody {
		return p, ClassBadAnswer
	}
	if json.Unmarshal(body, &p) != nil {
		return modelsPage{}, ClassBadAnswer
	}
	return p, ""
}
