package bundle

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Drop kind and the fixed reason the bundle path records when the config
// bundle cannot be built. The strings are user-facing and pinned by tests, so
// they live here as constants the session layer reuses instead of retyping.
const (
	KindBundle         = "bundle"
	ReasonBundleFailed = "the config bundle could not be built; this box runs without your CLAUDE.md, skills, MCP servers, settings and plugins"
)

// snapshotSlots are the names of the host plugin snapshots an earlier build
// made beside its bundles ("plugins-<slot>-<token>", one per slot: the two
// small json files, cache/ and marketplaces/). Since Library slice 2 no build
// makes one; GC still knows the names so it collects the old ones once no
// container mounts them (isSnapshotName).
var snapshotSlots = []string{"json", "cache", "marketplaces"}

// linkStaysInEntry is true when the link at rel, with target, resolves inside
// the entry rel belongs to (rel's first element): the target is relative, every
// step of it resolved lexically from the link's dir stays inside that entry,
// and no step before the last is itself a link. That last rule is what makes
// the lexical answer the real one: cache/a/hop -> .. is inside, but a link
// "hop/../../x" through it would climb from where hop really points, not from
// where the text says. The source tree is the copy's source and is walked as is
// (static plugin content), so checking it there is checking what is copied.
func linkStaysInEntry(src *os.Root, rel, target string) bool {
	if target == "" || filepath.IsAbs(target) {
		return false
	}
	entry, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	inside := func(p string) bool { return p == entry || strings.HasPrefix(p, entry+string(filepath.Separator)) }
	cur := filepath.Dir(rel)
	steps := strings.Split(filepath.ToSlash(target), "/")
	for i, step := range steps {
		switch step {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
		default:
			cur = filepath.Join(cur, step)
		}
		if !inside(cur) {
			return false
		}
		if i < len(steps)-1 {
			if fi, err := src.Lstat(cur); err != nil || !fi.IsDir() {
				return false // a link, or nothing there: cannot be vouched for
			}
		}
	}
	return true
}

// maxCredFile bounds the json files read for the credential check.
const maxCredFile = 1 << 20

// jsonHasURLCredentials applies hasURLCredentials to doc, failing closed. It is
// true when doc is not valid json (it cannot be vouched for), when the RAW bytes
// carry a credentialed URL (the raw file is what the box can read), or when any
// DECODED string token does: json escapes (https:\/\/tok@h, \u0040, \u002f)
// decode to a credentialed URL that a regex over the raw text never sees. Every
// token is checked, object keys and duplicate keys included, so a value shadowed
// by a later duplicate is not lost the way it is when decoding into a map.
func jsonHasURLCredentials(doc []byte) bool {
	if !json.Valid(doc) || hasURLCredentials(doc) {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true
		}
		if s, ok := tok.(string); ok && hasURLCredentials([]byte(s)) {
			return true
		}
	}
}

// urlAuthority matches scheme://authority@ where the authority runs to the first
// / ? # quote or space, so an @ later in a path or query is not userinfo.
var urlAuthority = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*)://([^/?#\s"'\\<>]*)@`)

// hasURLCredentials is the rule for a URL in a json file. Any non-empty userinfo
// is a credential for EVERY scheme (http, https, git+https, ftp, ...: a token is
// spelled user@ or user:pass@ and an allowlist of "http-like" schemes has
// differentials), with one exception: ssh and git+ssh with no password, where
// git@ is just the account name. So https://tok@h, git+https://tok@h, ftp://u@h
// and ssh://git:pw@h are refused; ssh://git@h/o/r, scp-style git@h:o/r.git (no
// scheme) and an empty https://@h are not.
func hasURLCredentials(b []byte) bool {
	for _, m := range urlAuthority.FindAllSubmatch(b, -1) {
		scheme, userinfo := strings.ToLower(string(m[1])), string(m[2])
		if userinfo == "" {
			continue
		}
		if (scheme == "ssh" || scheme == "git+ssh") && !strings.Contains(userinfo, ":") {
			continue
		}
		return true
	}
	return false
}
