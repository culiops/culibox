package docscheck

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const root = "../.."

// The files checked for links and house style.
var docFiles = []string{"README.md", "docs/INSTALL.md", "docs/MACOS.md", "docs/UPGRADING.md", "docs/STORE.md", "docs/TELEGRAM.md"}

func rd(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var fenceRE = regexp.MustCompile("(?s)```.*?```")

func outsideFences(md string) string { return fenceRE.ReplaceAllString(md, "") }

var (
	slugDrop  = regexp.MustCompile(`[^\p{L}\p{N} _-]`)
	headingRE = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*$`)
	anchorRE  = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
)

// slug is GitHub's anchor for a heading: lower case, backticks and punctuation dropped, spaces to hyphens.
func slug(h string) string {
	h = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(h, "`", "")))
	return strings.ReplaceAll(slugDrop.ReplaceAllString(h, ""), " ", "-")
}

func headingSlugs(md string) map[string]bool {
	out := map[string]bool{}
	for _, l := range strings.Split(outsideFences(md), "\n") {
		for _, m := range anchorRE.FindAllStringSubmatch(l, -1) {
			out[m[1]] = true
		}
		if m := headingRE.FindStringSubmatch(l); m != nil {
			out[slug(m[1])] = true
		}
	}
	return out
}

func section(t *testing.T, md string, level int, title string) string {
	t.Helper()
	head := "\n" + strings.Repeat("#", level) + " " + title + "\n"
	i := strings.Index(md, head)
	if i < 0 {
		t.Fatalf("no %q heading at level %d", title, level)
	}
	rest := md[i+len(head):]
	if loc := regexp.MustCompile(`\n#{1,` + strconv.Itoa(level) + `} `).FindStringIndex(rest); loc != nil {
		rest = rest[:loc[0]]
	}
	return rest
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"What `culibox init` does": "what-culibox-init-does",
		"Security, read this":      "security-read-this",
		"From source (manual)":     "from-source-manual",
		"Run as a service":         "run-as-a-service",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

var linkRE = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// Every relative link in docFiles points at a file that exists and, for a .md target, at a heading that exists.
func TestRelativeLinksResolve(t *testing.T) {
	for _, f := range docFiles {
		for _, m := range linkRE.FindAllStringSubmatch(outsideFences(rd(t, f)), -1) {
			target := m[1]
			if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			file, anchor, _ := strings.Cut(target, "#")
			path := f
			if file != "" {
				path = filepath.ToSlash(filepath.Join(filepath.Dir(f), file))
				if _, err := os.Stat(filepath.Join(root, path)); err != nil {
					t.Errorf("%s links to %s: %v", f, target, err)
					continue
				}
			}
			if anchor != "" && strings.HasSuffix(path, ".md") && !headingSlugs(rd(t, path))[anchor] {
				t.Errorf("%s links to %s: no heading with that anchor", f, target)
			}
		}
	}
}

var inboundRE = regexp.MustCompile(`\b(INSTALL|MACOS|UPGRADING|STORE)\.md#([A-Za-z0-9_-]+)|\b(README)\.md#(quick-start)\b`)

// Anything anywhere (other docs, Go, scripts) that links into INSTALL, MACOS, UPGRADING, STORE
// (or README#quick-start) must hit a heading that still exists. README anchors other than
// #quick-start are not checked: FEATURES.md and AWS.md already point at three README headings
// that do not exist (a pre-existing gap, outside this batch).
func TestInboundAnchorsResolve(t *testing.T) {
	target := map[string]string{"INSTALL": "docs/INSTALL.md", "MACOS": "docs/MACOS.md", "UPGRADING": "docs/UPGRADING.md", "STORE": "docs/STORE.md", "README": "README.md"}
	slugs := map[string]map[string]bool{}
	for k, p := range target {
		slugs[k] = headingSlugs(rd(t, p))
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", ".superpowers", "node_modules", "handover", "superpowers", "vendor":
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		switch filepath.Ext(p) {
		case ".md", ".go", ".sh", ".html", ".js":
		default:
			return nil
		}
		if fi, e := d.Info(); e != nil || fi.Size() > 1<<20 {
			return nil
		}
		b, e := os.ReadFile(p)
		if e != nil {
			return e
		}
		if !bytes.Contains(b, []byte(".md#")) {
			return nil
		}
		for _, m := range inboundRE.FindAllStringSubmatch(string(b), -1) {
			name, anchor := m[1], m[2]
			if name == "" {
				name, anchor = m[3], m[4]
			}
			if !slugs[name][anchor] {
				t.Errorf("%s links to %s.md#%s: no such heading", p, name, anchor)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// House style (design §4): no em dashes in public copy.
func TestNoEmDash(t *testing.T) {
	for _, f := range docFiles {
		if strings.Contains(rd(t, f), "—") {
			t.Errorf("%s has an em dash", f)
		}
	}
}

// The hero under the title block is either the demo video (a GitHub user-attachments asset URL alone
// on its line, which GitHub renders as a player) or docs/images/hero.png.
var heroVideo = regexp.MustCompile(`(?m)^https://github\.com/user-attachments/assets/[0-9a-f-]{36}$`)

// heroAt returns where the README's hero starts (the first video or PNG), or -1 when it has none.
func heroAt(r string) int {
	at := strings.Index(r, "docs/images/hero.png")
	if loc := heroVideo.FindStringIndex(r); loc != nil && (at < 0 || loc[0] < at) {
		at = loc[0]
	}
	return at
}

// A README hero must exist. When it is docs/images/hero.png, the file must exist, be a PNG and have
// alt text.
func TestHero(t *testing.T) {
	r := rd(t, "README.md")
	if heroAt(r) < 0 {
		t.Fatal("README has no hero: neither the demo video URL nor docs/images/hero.png")
	}
	if !strings.Contains(r, "docs/images/hero.png") {
		return
	}
	b, err := os.ReadFile(filepath.Join(root, "docs/images/hero.png"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 8 || string(b[1:4]) != "PNG" {
		t.Error("docs/images/hero.png is not a PNG")
	}
	if !regexp.MustCompile(`!\[[^\]]{10,}\]\(docs/images/hero\.png\)`).MatchString(r) {
		t.Error("the hero image needs alt text of at least 10 characters")
	}
}

const needText = "Linux, or macOS 13+ on Apple Silicon; Docker Engine (on macOS, colima, which `culibox init` installs with your OK); Claude Code with a Claude subscription. Anthropic API keys and Amazon Bedrock are not supported."

func quickStart(t *testing.T) string {
	t.Helper()
	r := rd(t, "README.md")
	i := strings.Index(r, "\n## Quick start\n")
	if i < 0 {
		t.Fatal("no Quick start heading")
	}
	rest := r[i+1:]
	if j := strings.Index(rest[3:], "\n## "); j >= 0 {
		rest = rest[:j+3]
	}
	return rest
}

// F5: a "You need" line under the title block, Quick start directly under it, the story after.
func TestReadmeLeadsWithWhatYouNeed(t *testing.T) {
	r := rd(t, "README.md")
	need := "**You need:** " + needText + " Intel macOS is untested."
	hero := heroAt(r)
	div, n := strings.Index(r, "</div>"), strings.Index(r, need)
	qs, why := strings.Index(r, "\n## Quick start\n"), strings.Index(r, "\n## Why I built this\n")
	if !(div >= 0 && div < hero && hero < n && n < qs && qs < why) {
		t.Fatalf("want title block, hero, You need, Quick start, Why I built this in that order; got %d %d %d %d %d %d", div, hero, n, qs, why, len(r))
	}
	if strings.TrimSpace(r[n+len(need):qs]) != "" {
		t.Error("Quick start must follow the You need line directly")
	}
	if strings.Contains(r, "Boxed sessions also need Docker on Linux, or") {
		t.Error("the old Quick start intro is replaced by the You need line")
	}
	if !strings.Contains(r, "[Quick start](#quick-start)") {
		t.Error("the nav link to Quick start is kept")
	}
}

func TestReadmeQuickStartFacts(t *testing.T) {
	qs := quickStart(t)
	for _, want := range []string{
		"asks for your workspace folder, offers to set up a Claude token for boxes (with a passphrase for the encrypted store on Linux), and downloads the box image (about 4 GB)",
		"If `culibox: command not found`, run `~/.local/bin/culibox serve`",
		"On a remote machine, forward the port (`ssh -L 8899:127.0.0.1:8899 <host>`) and open the URL on your laptop. See [Remote access](docs/REMOTE-ACCESS.md).",
	} {
		if !strings.Contains(qs, want) {
			t.Errorf("Quick start lacks %q", want)
		}
	}
	if i := strings.Index(qs, "culibox serve\n```"); i < 0 || i > strings.Index(qs, "asks for your workspace folder") {
		t.Error("the three commands come first, the facts after them")
	}
}

var sameMachineRE = regexp.MustCompile(`browser on the same (machine|Mac)`)

// N8: "open it on the same machine" is true for the loopback bind and useless from a laptop;
// the remote hint must follow within a few lines.
func TestSameMachineHasRemoteHint(t *testing.T) {
	files := []string{"README.md", "docs/INSTALL.md", "docs/MACOS.md"}
	for _, f := range files {
		src := rd(t, f)
		if !sameMachineRE.MatchString(src) {
			t.Errorf("%s: no same-machine sentence found; the test would pass vacuously (was the phrase reworded?)", f)
		}
		for _, loc := range sameMachineRE.FindAllStringIndex(src, -1) {
			rest := src[loc[1]:]
			if len(rest) > 900 {
				rest = rest[:900]
			}
			if !strings.Contains(rest, "ssh -L") {
				t.Errorf("%s: a same-machine sentence at byte %d has no `ssh -L` hint within 900 bytes", f, loc[0])
			}
		}
	}
}

// firstUse: the first occurrence of term in the README sits inside the glossed snippet.
func firstUse(t *testing.T, r, term, snippet string) {
	t.Helper()
	s := strings.Index(r, snippet)
	if s < 0 {
		t.Errorf("README lacks %q", snippet)
		return
	}
	if i := strings.Index(r, term); i < s || i >= s+len(snippet) {
		t.Errorf("first use of %q (byte %d) is not in %q (byte %d)", term, i, snippet, s)
	}
}

func TestReadmeGlossesAndSharpEdge(t *testing.T) {
	r := rd(t, "README.md")
	firstUse(t, r, "Minted", "Minted (issued fresh per session), valid for 15 minutes")
	firstUse(t, r, "write window", "unless you grant a write window, a time-limited write grant you approve")
	firstUse(t, r, "profile", "a profile (a saved session setup) can widen it")
	firstUse(t, r, "tier", "host tier (the agent runs as you, outside any box)")
	const edge = "`culibox init` writes a config that makes boxes the default; do not start `culibox serve` before init finishes, and do not skip through setup like you are accepting cookie banners."
	if !strings.Contains(r, edge) {
		t.Error("line 48 clause not replaced as pinned (rulings 2)")
	}
	if strings.Contains(r, "includes a step for this") {
		t.Error("the vague clause is gone")
	}
}

func TestReadmeFAQAndDocsTable(t *testing.T) {
	r := rd(t, "README.md")
	for _, want := range []string{
		"### Can I use an Anthropic API key or Amazon Bedrock?\n\nNot today. CuliBox supports Claude Code signed in with a Claude subscription; boxes use a token from `claude setup-token`.",
		"| [Install](docs/INSTALL.md) | Requirements, what `culibox init` asks, the installer,",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("README lacks %q", want)
		}
	}
	faq := r[strings.Index(r, "## FAQ"):]
	if i, j := strings.Index(faq, "### Can I use another agent?"), strings.Index(faq, "### Can I use an Anthropic API key"); !(i >= 0 && i < j) {
		t.Error("the API-key question follows 'Can I use another agent?'")
	}
}

const installMD = "docs/INSTALL.md"

func TestInstallRequirements(t *testing.T) {
	md := rd(t, installMD)
	req := section(t, md, 2, "Requirements")
	last := -1
	for _, want := range []string{
		"Linux, or macOS 13+ on Apple Silicon",
		"Docker Engine",
		"Not Docker Desktop on Linux.",
		"Claude Code",
		"API keys and Amazon Bedrock are not supported",
		"about 4 GB",
	} {
		i := strings.Index(req, want)
		if i < 0 || i < last {
			t.Errorf("Requirements: %q missing or out of order (want OS, Docker, not Desktop, Claude, unsupported, size)", want)
		}
		last = max(last, i)
	}
	for _, no := range []string{"Go 1.26", "Node.js"} {
		if strings.Contains(req, no) {
			t.Errorf("Requirements still lists %q; it belongs under From source", no)
		}
	}
	from := section(t, md, 2, "From source (manual)")
	for _, want := range []string{"Go 1.26.12 or newer (see `go.mod`)", "Node.js"} {
		if !strings.Contains(from, want) {
			t.Errorf("From source lacks %q", want)
		}
	}
	// "This is what ..." must follow the heading directly, or "This" points at the Go sentence.
	if !strings.HasPrefix(from, "\nThis is what `setup.sh --from-source` and `culibox init` do for you.\n\nYou need Go") {
		t.Error("From source opens with 'This is what ... do for you.', then the Go/Node sentence")
	}
}

func tableRows(sec string) [][]string {
	var rows [][]string
	for _, l := range strings.Split(sec, "\n") {
		if strings.HasPrefix(l, "| ") && !strings.HasPrefix(l, "| Step") && !strings.HasPrefix(l, "|---") {
			cells := strings.Split(strings.Trim(l, "| "), " | ")
			rows = append(rows, cells)
		}
	}
	return rows
}

func TestInstallInitTable(t *testing.T) {
	md := rd(t, installMD)
	sec := section(t, md, 3, "What `culibox init` asks")
	if !strings.Contains(sec, "| Step | What it asks | Why |") {
		t.Error("table header is Step | What it asks | Why")
	}
	rows := tableRows(sec)
	if len(rows) != 8 {
		t.Fatalf("want 8 steps, got %d", len(rows))
	}
	for i, r := range rows {
		if len(r) != 3 {
			t.Errorf("row %d has %d cells, want 3", i+1, len(r))
		}
	}
	for i, title := range []string{"Dependencies", "Data root", "Workspace folder", "VM size (macOS only)", "Config", "Claude token", "Box setup", "Doctor and login URL"} {
		if !strings.HasPrefix(rows[i][0], title) {
			t.Errorf("row %d starts %q, want %q", i+1, rows[i][0], title)
		}
	}
	// the design's pinned copy (Batch D, F6, DC8 to DC13)
	for _, want := range []string{
		"Do not start `culibox serve` yet",
		"Workspace folder:",
		"Give one project folder.",
		"your files and checked-out branch are not touched",
		"Any other folder is shared read/write",
		"A folder boxed in place before it was a repo",
		"[CLONE-MODE.md](CLONE-MODE.md#a-git-repo-boxes-as-a-private-copy)",
		"Use this folder anyway? [y/N]`. Answering No asks for the folder again, so you can give one repo.",
		"Set up a Claude token for boxes now? [Y/n]",
		"no store and no token",
		"`culibox store unlock`",
		"saves on the `default` account",
		"Sessions on Host keep your own login; they use this token only when that login has ended.",
		"An install that still has a `claude-box` account",
		"about 4 GB",
		"ssh -L",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("init table lacks %q", want)
		}
	}
	if strings.Contains(md, "`culibox init` does all of this") {
		t.Error("init only offers the token now (DC8); the sentence at the end of From source step 3 says so")
	}
}

func TestInstallTarballVersion(t *testing.T) {
	md := rd(t, installMD)
	if regexp.MustCompile(`(?m)^VERSION=[0-9]`).MatchString(md) {
		t.Error("a literal VERSION is a copy-paste default that goes stale")
	}
	s := section(t, md, 2, "Install from a release tarball")
	for _, want := range []string{"VERSION=X.Y.Z", "newest number on the [Releases page](https://github.com/culiops/culibox/releases)", "without the leading `v`"} {
		if !strings.Contains(s, want) {
			t.Errorf("tarball recipe lacks %q", want)
		}
	}
}

func TestInstallSetupShSection(t *testing.T) {
	s := section(t, rd(t, installMD), 2, "Install with setup.sh")
	if strings.Contains(s, "short POSIX") {
		t.Error(`"short" goes: setup.sh is hundreds of lines`)
	}
	if n := strings.Count(s, "\n- "); n < 4 {
		t.Errorf("the setup.sh paragraph is now a list of at least 4 items, got %d", n)
	}
	for _, fact := range []string{
		"never uses `sudo`", "temporary folder that it removes", "brew install go", "restarts `culibox service`",
		"`culibox box setup`", "`culibox doctor`", "`--from-source`", "`--init`", "`--prefix DIR`", "`--version vX.Y.Z`",
		"[What `culibox init` asks](#what-culibox-init-asks)",
		"Every step of `setup.sh` and `culibox init`, so you can do it by hand, is in [docs/MACOS.md](MACOS.md#install)",
	} {
		if !strings.Contains(s, fact) {
			t.Errorf("setup.sh list lost %q", fact)
		}
	}
}

func TestInstallHistoryLivesInNote(t *testing.T) {
	md := rd(t, installMD)
	note := section(t, md, 2, "Notes on older releases")
	for _, v := range []string{"v0.35.0", "v0.36.0"} {
		if !strings.Contains(note, v) {
			t.Errorf("the note on older releases lost %s", v)
		}
	}
	rest := strings.Replace(md, note, "", 1)
	for _, v := range []string{"v0.35", "v0.36", "0.36.0", "0.35.0"} {
		if strings.Contains(rest, v) {
			t.Errorf("%s outside the note on older releases", v)
		}
	}
}

func TestInstallOptionalLabelAndPathNote(t *testing.T) {
	md := rd(t, installMD)
	if !strings.Contains(md, "**2. Optional: try it without a box (not contained: the agent runs as you).**") {
		t.Error("step 2 label not relabelled")
	}
	if strings.Contains(md, "Try it uncontained") {
		t.Error("the old label is gone")
	}
	s := section(t, md, 2, "Install with setup.sh")
	if !strings.Contains(s, "If `culibox: command not found`, `~/.local/bin` is not on your `PATH`: run `~/.local/bin/culibox serve`") {
		t.Error("the PATH note follows the serve command")
	}
}

func TestInstallMaintenance(t *testing.T) {
	md := rd(t, installMD)
	m := section(t, md, 2, "Maintenance")
	if !strings.HasPrefix(strings.TrimSpace(m), "After a successful `box setup`, it removes the old box images that are safe to lose") {
		t.Error("Maintenance starts with the moved pruning paragraph")
	}
	if strings.Count(md, "it removes the old box images that are safe to lose") != 1 {
		t.Error("the pruning paragraph is moved, not copied")
	}
	svc, mt, up := strings.Index(md, "\n## Run as a service\n"), strings.Index(md, "\n## Maintenance\n"), strings.Index(md, "\n## Upgrading\n")
	if !(svc >= 0 && svc < mt && mt < up) {
		t.Error("Maintenance sits between Run as a service and Upgrading")
	}
	if n := strings.Index(md, "\n## Notes on older releases\n"); !(mt < n && n < up) {
		t.Error("Notes on older releases sits after Maintenance and before Upgrading")
	}
	if !strings.Contains(section(t, md, 2, "From source (manual)"), "[Maintenance](#maintenance)") {
		t.Error("step 3 points at Maintenance")
	}
}

func TestMacosInitSteps(t *testing.T) {
	sec := section(t, rd(t, "docs/MACOS.md"), 3, "What `culibox init` does")
	for _, want := range []string{
		"[INSTALL.md](INSTALL.md#what-culibox-init-asks)",
		"Give one project folder",
		"Use this folder anyway? [y/N]",
		"Set up a Claude token for boxes now? [Y/n]",
		"no store and no token",
		"`ACCT_DEFAULT_TOKEN`",
		"no passphrase",
		"ssh -L",
		"<this host>",
		"it sets no `account` (step 6 does, only on an install that still has a `claude-box` account)",
		"Link the claude profile to account claude-box?",
		"`needs attention`",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("MACOS.md init section lacks %q", want)
		}
	}
	if !strings.Contains(sec, "== step N/8") {
		t.Error("the 8-step shape stays (the headings and steps are linked from CONFIG.md)")
	}
	c, k := strings.Index(sec, "**Config.**"), strings.Index(sec, "**Claude token.**")
	if c < 0 || k < 0 || c > k {
		t.Error("MACOS.md init section lists **Config.** before **Claude token.**, as init runs them")
	}
}

func TestUpgradingAndStoreLines(t *testing.T) {
	if !strings.Contains(rd(t, "docs/UPGRADING.md"), "A fresh install's first start makes no backup: `culibox init` stamps a data root it creates as current.") {
		t.Error("UPGRADING step 3 lacks the fresh-install sentence (DC12)")
	}
	if !strings.Contains(rd(t, "docs/STORE.md"), "It can skip the token, and then no store is made.") {
		t.Error("STORE lacks the skip sentence")
	}
	if !strings.Contains(rd(t, "docs/STORE.md"), "`ACCT_DEFAULT_TOKEN`") {
		t.Error("STORE lacks the default account's store id")
	}
	one := section(t, rd(t, "docs/UPGRADING.md"), 2, "One account: `default` holds the box token")
	for _, want := range []string{"**Combine**", "**Keep separate**", "Without having combined", "After combining", "Nothing is deleted", "`~/.claude/projects` is a link"} {
		if !strings.Contains(one, want) {
			t.Errorf("UPGRADING one-account section lacks %q", want)
		}
	}
	if !strings.Contains(rd(t, "docs/UPGRADING.md"), "| `personal-account.json` |") {
		t.Error("UPGRADING's data table lacks personal-account.json")
	}
}

// initSource is the text of cmd/culibox/init*.go without the tests, so a doc
// can be checked against what init prints.
func initSource(t *testing.T) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(root, "cmd/culibox/init*.go"))
	var b strings.Builder
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(src)
		}
	}
	return b.String()
}

func TestInitDocsMatchCode(t *testing.T) {
	code := initSource(t)
	sec := section(t, rd(t, installMD), 3, "What `culibox init` asks")
	rows := tableRows(sec)
	if m := regexp.MustCompile(`initSteps\s*=\s*(\d+)`).FindStringSubmatch(code); m == nil || strconv.Itoa(len(rows)) != m[1] {
		t.Fatalf("init has initSteps=%v, the table has %d rows", m, len(rows))
	}
	// The order the steps run in is the order of the step calls in runInit
	// (`initXxxStep(u, ...)`, the first argument being the UI). Each step
	// function opens with u.begin("<title>"): that title is the table row's
	// first cell, so the rows must follow the call order. initLinkAccount also
	// takes u but is not a numbered step: it never calls begin, and is skipped.
	body := code[strings.Index(code, "func runInit("):]
	body = body[:strings.Index(body, "\n}\n")]
	var titles []string
	for _, c := range regexp.MustCompile(`\b(init\w+Step)\(u,`).FindAllStringSubmatch(body, -1) {
		fn := code[strings.Index(code, "func "+c[1]+"("):]
		b := regexp.MustCompile(`u\.begin\("([^"]+)"\)`).FindStringSubmatch(fn)
		if b == nil {
			t.Fatalf("%s has no u.begin title", c[1])
		}
		titles = append(titles, b[1])
	}
	if len(titles) != len(rows) {
		t.Fatalf("runInit calls %d step functions (%v), the table has %d rows", len(titles), titles, len(rows))
	}
	for i, title := range titles {
		if !strings.HasPrefix(strings.ToLower(rows[i][0]), strings.ToLower(title)) {
			t.Errorf("row %d is %q, but init's step %d is %q: the table must follow the order the steps run", i+1, rows[i][0], i+1, title)
		}
	}
	// prompts and sentences the table quotes; each must be in the code as printed
	for _, q := range []string{
		"Workspace folder:",
		"Set up a Claude token for boxes now?",
		"Use this folder anyway?",
		"Do not start `culibox serve` yet",
		"Sessions on Host keep your own login; they use this token only when that login has ended.",
		"ssh -L",
	} {
		if !strings.Contains(sec, q) {
			t.Errorf("table does not quote %q", q)
		}
		if !strings.Contains(code, q) {
			t.Errorf("the table quotes %q but cmd/culibox/init*.go does not print it: fix the table to the merged text", q)
		}
	}
}
