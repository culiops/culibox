package library

import (
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The row's line for each shipped tool, gcloud too, so Task 14 finds its own.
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
	for _, name := range []string{"eksctl", "terragrunt", "opentofu", "sops", "gitleaks"} {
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

// Where each pin downloads from, up to the repository. A bumped pin that points
// at a fork or another project's release fails here.
func TestShippedToolPinsKeepTheirRepository(t *testing.T) {
	repos := map[string]string{
		"eksctl":     "https://github.com/eksctl-io/eksctl/",
		"terragrunt": "https://github.com/gruntwork-io/terragrunt/",
		"opentofu":   "https://github.com/opentofu/opentofu/",
		"sops":       "https://github.com/getsops/sops/",
		"gitleaks":   "https://github.com/gitleaks/gitleaks/",
	}
	for _, st := range shippedTools {
		repo, ok := repos[st.Name]
		if !ok {
			t.Errorf("%s: name its repository here", st.Name)
			continue
		}
		for _, f := range st.Spec.Files {
			if !strings.HasPrefix(f.URL, repo+"releases/download/") {
				t.Errorf("%s %s: %s is not a release of %s", st.Name, f.Arch, f.URL, repo)
			}
		}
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
