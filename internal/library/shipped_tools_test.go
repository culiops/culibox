package library

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/toolstore"
)

// The row's line for each shipped tool.
var shippedToolLines = map[string]string{
	"eksctl":     "Create and manage EKS clusters",
	"terragrunt": "Run Terraform or OpenTofu across many modules",
	"opentofu":   "Plan and apply infrastructure from code",
	"sops":       "Edit and decrypt secret files",
	"gitleaks":   "Find secrets in files and git history",
	"gcloud":     "Manage Google Cloud from the command line",
}

// The upkeep test: a bumped pin that lost a fingerprint, or took the other
// processor's file, fails here with the tool's name.
func TestShippedToolsHaveBothArchHashes(t *testing.T) {
	// The words an asset name uses for each processor.
	words := map[string][]string{"amd64": {"amd64", "x64", "x86_64"}, "arm64": {"arm64", "linux-arm."}}
	for _, st := range shippedTools {
		count := map[string]int{}
		for _, f := range st.Spec.Files {
			count[f.Arch]++
			if !digestRE.MatchString(f.SHA256) {
				t.Errorf("%s %s: no sha256 of 64 hex characters", st.Name, f.Arch)
			}
			if f.Size <= 0 {
				t.Errorf("%s %s: no size", st.Name, f.Arch)
			}
			switch f.Format {
			case "tar.gz", "tar.xz", "zip", "bare":
			default:
				t.Errorf("%s %s: format %q", st.Name, f.Arch, f.Format)
			}
			u, err := url.Parse(f.URL)
			if err != nil || u.Scheme != "https" || (u.Host != "github.com" && u.Host != "dl.google.com") {
				t.Errorf("%s %s: not an https github.com or dl.google.com URL: %s", st.Name, f.Arch, f.URL)
				continue
			}
			asset := strings.ToLower(path.Base(u.Path))
			for arch, ws := range words {
				has := false
				for _, w := range ws {
					has = has || strings.Contains(asset, w)
				}
				if has != (arch == f.Arch) {
					t.Errorf("%s %s: the file %s is not for this processor", st.Name, f.Arch, asset)
				}
			}
		}
		if len(st.Spec.Files) != 2 || count["amd64"] != 1 || count["arm64"] != 1 {
			t.Errorf("%s: needs exactly one amd64 and one arm64 file, has %v", st.Name, count)
		}
	}
}

func TestShippedToolPinsAreOldEnough(t *testing.T) {
	for _, st := range shippedTools {
		released, err1 := time.Parse(time.DateOnly, st.Released)
		checked, err2 := time.Parse(time.DateOnly, st.Checked)
		if err1 != nil || err2 != nil {
			t.Errorf("%s: Released %q, Checked %q are not days", st.Name, st.Released, st.Checked)
			continue
		}
		if checked.Sub(released) < 14*24*time.Hour {
			t.Errorf("%s: released %s, less than 14 days before %s", st.Name, st.Released, st.Checked)
		}
		if got := st.Spec.Published.UTC().Format(time.DateOnly); got != st.Released {
			t.Errorf("%s: published %s, released %s", st.Name, got, st.Released)
		}
	}
}

func TestShippedToolVersionInURL(t *testing.T) {
	for _, st := range shippedTools {
		for _, f := range st.Spec.Files {
			u, err := url.Parse(f.URL)
			if err != nil {
				t.Errorf("%s: %v", st.Name, err)
				continue
			}
			// GitHub: /<owner>/<repo>/releases/download/<tag>/<asset>.
			seg := strings.Split(u.Path, "/")
			if u.Host == "github.com" {
				if len(seg) != 7 || seg[3] != "releases" || seg[4] != "download" || seg[5] != "v"+st.Spec.Version {
					t.Errorf("%s: the tag in %s is not v%s", st.Name, f.URL, st.Spec.Version)
				}
			} else if !strings.Contains(path.Base(u.Path), "-"+st.Spec.Version+"-") {
				t.Errorf("%s: %s does not name version %s", st.Name, f.URL, st.Spec.Version)
			}
		}
	}
}

func TestShippedToolsHaveADescription(t *testing.T) {
	seen := map[string]bool{}
	for _, st := range shippedTools {
		if seen[st.Name] {
			t.Errorf("%s is listed twice", st.Name)
		}
		seen[st.Name] = true
		if want, ok := shippedToolLines[st.Name]; !ok || st.Description != want {
			t.Errorf("%s: description %q, want %q", st.Name, st.Description, want)
		}
	}
	for _, name := range []string{"eksctl", "terragrunt", "opentofu", "sops", "gitleaks", "gcloud"} {
		if !seen[name] {
			t.Errorf("%s is not listed", name)
		}
	}
}

func TestShippedToolsValidate(t *testing.T) {
	for _, st := range shippedTools {
		if !ValidName(st.Name) {
			t.Errorf("%s: not an entry name", st.Name)
		}
		if err := st.Spec.validate(OriginShipped); err != nil {
			t.Errorf("%s: %v", st.Name, err)
		}
	}
}

// The weekly check reads the pins out of shipped_tools.go as text. A change of
// the table's shape that it can no longer read fails here, not some Monday.
func TestShippedToolPinsReadByScript(t *testing.T) {
	var want []string
	for _, st := range shippedTools {
		for _, f := range st.Spec.Files {
			want = append(want, strings.Join([]string{st.Name, st.Spec.Version, f.Arch, f.URL}, "\t"))
		}
	}
	out, err := exec.Command("bash", "../../scripts/ci/shipped-tools.sh", "-p").Output()
	if err != nil {
		t.Fatalf("shipped-tools.sh -p: %v", err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("the script reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The shipped gitleaks and the one that scans this repository are bumped together.
func TestShippedGitleaksMatchesCI(t *testing.T) {
	b, err := os.ReadFile("../../scripts/ci/gitleaks-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^version=(\S+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("scripts/ci/gitleaks-install.sh has no version= line")
	}
	i := slices.IndexFunc(shippedTools, func(st shippedTool) bool { return st.Name == "gitleaks" })
	if i < 0 {
		t.Fatal("gitleaks is not a shipped tool")
	}
	if got := shippedTools[i].Spec.Version; got != string(m[1]) {
		t.Errorf("shipped gitleaks is %s, scripts/ci/gitleaks-install.sh has %s", got, m[1])
	}
}

// Where each pin downloads from: the repository's releases, or for gcloud the
// publisher's own download folder. A bumped pin that points at a fork, another
// project's release or another host fails here.
func TestShippedToolPinsKeepTheirRepository(t *testing.T) {
	from := map[string]string{
		"eksctl":     "https://github.com/eksctl-io/eksctl/releases/download/",
		"terragrunt": "https://github.com/gruntwork-io/terragrunt/releases/download/",
		"opentofu":   "https://github.com/opentofu/opentofu/releases/download/",
		"sops":       "https://github.com/getsops/sops/releases/download/",
		"gitleaks":   "https://github.com/gitleaks/gitleaks/releases/download/",
		"gcloud":     "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/",
	}
	for _, st := range shippedTools {
		prefix, ok := from[st.Name]
		if !ok {
			t.Errorf("%s: name where it downloads from here", st.Name)
			continue
		}
		for _, f := range st.Spec.Files {
			if !strings.HasPrefix(f.URL, prefix) {
				t.Errorf("%s %s: %s does not start with %s", st.Name, f.Arch, f.URL, prefix)
			}
		}
	}
}

// gcloud ships without the Python it bundles: that folder alone holds names
// that differ only in capitals, which the store refuses. Its programs then run
// on the image's Python, through the wrapper.
func TestShippedGcloudExcludesItsPython(t *testing.T) {
	i := slices.IndexFunc(shippedTools, func(st shippedTool) bool { return st.Name == "gcloud" })
	if i < 0 {
		t.Fatal("gcloud is not listed")
	}
	spec := shippedTools[i].Spec
	if want := []string{"google-cloud-sdk/platform/bundledpythonunix"}; !slices.Equal(spec.Exclude, want) {
		t.Errorf("exclude = %q, want %q", spec.Exclude, want)
	}
	for _, f := range spec.Files {
		if f.Format != "tar.gz" || f.Strip != 1 {
			t.Errorf("%s: format %q strip %d, want tar.gz and 1", f.Arch, f.Format, f.Strip)
		}
	}
	want := []ToolProgram{{Name: "gcloud", Path: "bin/gcloud"}, {Name: "gsutil", Path: "bin/gsutil"}, {Name: "bq", Path: "bin/bq"}}
	if !slices.Equal(spec.Programs, want) {
		t.Errorf("programs = %v, want %v", spec.Programs, want)
	}
	if spec.Env != string(toolstore.WrapperGcloud) {
		t.Errorf("env = %q, want the store's wrapper %q", spec.Env, toolstore.WrapperGcloud)
	}
	if spec.Notice != toolNoticeNoSignin {
		t.Errorf("notice = %q, want %q", spec.Notice, toolNoticeNoSignin)
	}
	// Its hosts are a wildcard, which a row cannot add by name.
	if len(spec.Hosts) != 0 {
		t.Errorf("hosts = %v, want none", spec.Hosts)
	}
}

// askedImage fails the test when the image cannot be asked. CheckPrograms only
// logs that and leaves the fact out, which here would pass unchecked.
type askedImage struct {
	t     *testing.T
	facts toolstore.Facts
}

func (a askedImage) answer(got map[string]bool, err error) (map[string]bool, error) {
	if err != nil {
		a.t.Errorf("the box image could not be asked: %v", err)
	}
	return got, err
}

func (a askedImage) Has(programs []string) (map[string]bool, error) {
	return a.answer(a.facts.Has(programs))
}

func (a askedImage) HasPaths(paths []string) (map[string]bool, error) {
	return a.answer(a.facts.HasPaths(paths))
}

func (a askedImage) Libraries() (map[string]bool, error) { return a.answer(a.facts.Libraries()) }

// What only the real files can show: that no shipped program is for the wrong
// processor or needs something the box image lacks. CULIBOX_TOOL_FILES is the
// store's folder of one processor, <data>/tools/store/<arch>, and
// CULIBOX_TOOL_IMAGE the box image docker has. A tool that is not installed
// there is skipped by name. Nothing is downloaded and no program is run.
func TestShippedToolHasNoFact(t *testing.T) {
	dir, image := os.Getenv("CULIBOX_TOOL_FILES"), os.Getenv("CULIBOX_TOOL_IMAGE")
	var facts toolstore.Facts
	var arch toolstore.Arch
	var root *os.Root
	if dir != "" {
		if image == "" {
			t.Fatal("set CULIBOX_TOOL_IMAGE to the box image: only it can say what a box has")
		}
		f := toolstore.NewImageFacts(bundle.ImageProber{Docker: "docker", Image: image}, toolstore.DockerExec, "shipped-tool-test")
		var err error
		if arch, err = f.Arch(); err != nil {
			t.Fatal(err)
		}
		facts = f
		if root, err = os.OpenRoot(dir); err != nil {
			t.Fatal(err)
		}
		defer root.Close()
	}
	checked := 0
	for _, st := range shippedTools {
		t.Run(st.Name, func(t *testing.T) {
			if dir == "" {
				t.Skip("CULIBOX_TOOL_FILES is not set to a folder of installed tools")
			}
			versions, err := fs.Glob(root.FS(), st.Name+"/*/files")
			if err != nil {
				t.Fatal(err)
			}
			if len(versions) == 0 {
				t.Skipf("%s is not installed under %s", st.Name, dir)
			}
			var programs []toolstore.Program
			for _, p := range st.Spec.Programs {
				programs = append(programs, toolstore.Program(p))
			}
			for _, files := range versions {
				checked++
				found, err := toolstore.CheckPrograms(root, path.Dir(files), programs, string(arch), askedImage{t, facts})
				if err != nil {
					t.Errorf("%s: %v", path.Dir(files), err)
				}
				for _, f := range found {
					t.Errorf("%s: %+v", path.Dir(files), f)
				}
			}
		})
	}
	// A folder that holds none of them is a mistake in what was asked.
	if dir != "" && checked == 0 {
		t.Errorf("no shipped tool is installed under %s", dir)
	}
}

// Terragrunt runs Terraform or OpenTofu, so its row names both registries.
func TestShippedTerragruntHosts(t *testing.T) {
	i := slices.IndexFunc(shippedTools, func(st shippedTool) bool { return st.Name == "terragrunt" })
	if i < 0 {
		t.Fatal("terragrunt is not listed")
	}
	want := []string{"registry.terraform.io", "releases.hashicorp.com", "registry.opentofu.org"}
	if got := shippedTools[i].Spec.Hosts; !slices.Equal(got, want) {
		t.Errorf("hosts = %v, want %v", got, want)
	}
}

func TestShippedToolsAreInTheList(t *testing.T) {
	got := ShippedTools()
	if len(got) != len(shippedTools) {
		t.Fatalf("%d entries for %d pins", len(got), len(shippedTools))
	}
	for i, e := range got {
		st := shippedTools[i]
		if e.Name != st.Name || e.Kind != KindTool || e.Origin != OriginShipped || e.Source.Type != SourceRelease ||
			e.Description != st.Description || e.Tool == nil || !reflect.DeepEqual(*e.Tool, st.Spec) {
			t.Errorf("%s: %+v, tool %+v", st.Name, e, e.Tool)
		}
		if err := e.Validate(); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
	}
	// A copy all the way down.
	for _, e := range got {
		e.Tool.Files[0].URL, e.Tool.Programs[0].Name = "x", "x"
		for i := range e.Tool.Hosts {
			e.Tool.Hosts[i] = "x"
		}
		for i := range e.Tool.Exclude {
			e.Tool.Exclude[i] = "x"
		}
	}
	for i, e := range ShippedTools() {
		if !reflect.DeepEqual(*e.Tool, shippedTools[i].Spec) || e.Tool.Files[0].URL == "x" {
			t.Errorf("%s: the table changed: %+v", e.Name, e.Tool)
		}
	}

	s := newTestStore(t)
	var listed []string
	for _, e := range s.List() {
		if e.Kind == KindTool {
			listed = append(listed, e.Name)
		}
	}
	if want := []string{"eksctl", "terragrunt", "opentofu", "sops", "gitleaks", "gcloud"}; !slices.Equal(listed, want) {
		t.Errorf("listed %q, want %q", listed, want)
	}
	e, ok := s.Get(KindTool, "gcloud")
	if !ok || e.Tool.Env != toolEnvGcloud || e.Tool.Notice != toolNoticeNoSignin || len(e.Tool.Exclude) != 1 {
		t.Errorf("gcloud: %v %+v", ok, e.Tool)
	}
}

// Ruling R4: the names are reserved for tools only.
func TestShippedToolNamesReserved(t *testing.T) {
	s := newTestStore(t)
	for _, st := range shippedTools {
		spec := goodTool()
		err := s.Add(Entry{Name: st.Name, Kind: KindTool, Source: Source{Type: SourceRelease}, Tool: &spec}, "", "web")
		if !errors.Is(err, ErrNameTaken) {
			t.Errorf("%s: an added tool: %v", st.Name, err)
		}
		if err := s.Add(mcpEntry(st.Name), "", "web"); err != nil {
			t.Errorf("%s: an MCP server: %v", st.Name, err)
		}
		if err := s.vacant(KindSkill, st.Name); err != nil {
			t.Errorf("%s: a skill: %v", st.Name, err)
		}
		if err := s.Remove(KindTool, st.Name, "web"); !errors.Is(err, ErrShipped) {
			t.Errorf("%s: removing the shipped tool: %v", st.Name, err)
		}
	}
	// An MCP server of such a name still loads at the next start.
	again, err := Open(s.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range shippedTools {
		if _, ok := again.Get(KindMCP, st.Name); !ok {
			t.Errorf("%s: the MCP server is gone after a restart, left out %q", st.Name, again.LeftOut())
		}
	}
}
