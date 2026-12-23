package library

import "time"

// shippedTool is one pinned tool of CuliBox's own list.
type shippedTool struct {
	Name, Description string
	Spec              ToolSpec
	// Released is the day the publisher released this version and Checked the
	// day the pin was read, both as "2006-01-02". A pin is at least 14 days old
	// when it is read, the box image's rule.
	Released, Checked string
	// PythonMin and PythonMax are the oldest and newest Python a tool that runs
	// on the image's own takes, read from the pinned archive. Empty for a tool
	// that needs none.
	PythonMin, PythonMax string
}

// ShippedTools returns a deep copy of the shipped tools as entries, in table
// order. They are not in the shipped table: its names are those of MCP servers,
// which an added server may then not have, and a tool's name is reserved for
// tools only.
func ShippedTools() []Entry {
	out := make([]Entry, len(shippedTools))
	for i, st := range shippedTools {
		spec := st.Spec.clone()
		out[i] = Entry{Name: st.Name, Kind: KindTool, Origin: OriginShipped, Description: st.Description,
			Source: Source{Type: SourceRelease}, Tool: &spec}
	}
	return out
}

// ShippedToolPython is the Python range of the shipped tool name, both empty
// when it needs none. The box image's tests hold its Python against it.
func ShippedToolPython(name string) (low, high string) {
	for _, st := range shippedTools {
		if st.Name == name {
			return st.PythonMin, st.PythonMax
		}
	}
	return "", ""
}

// shippedTools are the pins. For a GitHub release each sha256 and size is what
// the release API gave for the asset; the publisher's own checksums file was not
// compared, because a box cannot download release assets. For gcloud they are of
// the files as downloaded from dl.google.com, not compared with Google's table.
//
// Hosts names only the websites a row can add by exact name. AWS hosts are a
// wildcard, so eksctl and sops name none.
var shippedTools = []shippedTool{
	{
		Name: "eksctl", Description: "Create and manage EKS clusters",
		Spec: ToolSpec{
			Version: "0.233.0",
			Files: []ToolFile{
				{Arch: "amd64", Format: "tar.gz", Size: 40943758,
					URL:    "https://github.com/eksctl-io/eksctl/releases/download/v0.233.0/eksctl_Linux_amd64.tar.gz",
					SHA256: "0ee41167c9fd47b038ee9f35edda4cd5a653317d9580e819d8acd7ac101ef1fa"},
				{Arch: "arm64", Format: "tar.gz", Size: 36164920,
					URL:    "https://github.com/eksctl-io/eksctl/releases/download/v0.233.0/eksctl_Linux_arm64.tar.gz",
					SHA256: "e3e29f7f3a3669f1d36f5a40e2ff09371002dcbb18598598b346a1d9130b0ff1"},
			},
			Programs:  []ToolProgram{{Name: "eksctl", Path: "eksctl"}},
			Published: time.Date(2026, 12, 3, 23, 18, 47, 0, time.UTC),
		},
		Released: "2026-12-03", Checked: "2026-12-22",
	},
	// The bare binary, not the tar.gz: the file inside the tar.gz is named for
	// its processor, and a program has one path for both.
	{
		Name: "terragrunt", Description: "Run Terraform or OpenTofu across many modules",
		Spec: ToolSpec{
			Version: "1.2.4",
			Files: []ToolFile{
				{Arch: "amd64", Format: "bare", Size: 95109280,
					URL:    "https://github.com/gruntwork-io/terragrunt/releases/download/v1.2.4/terragrunt_linux_amd64",
					SHA256: "333353b0cf5de257062f8794028f6dafe3c321782776b3ae8462954afa740bf7"},
				{Arch: "arm64", Format: "bare", Size: 88015008,
					URL:    "https://github.com/gruntwork-io/terragrunt/releases/download/v1.2.4/terragrunt_linux_arm64",
					SHA256: "4dcd248653a7570030e2c8ef9df81473ed0fb22854cc792a39710a43567d5539"},
			},
			Programs:  []ToolProgram{{Name: "terragrunt", Path: "terragrunt"}},
			Published: time.Date(2026, 12, 3, 13, 52, 58, 0, time.UTC),
			Hosts:     []string{"registry.terraform.io", "releases.hashicorp.com", "registry.opentofu.org"},
		},
		Released: "2026-12-03", Checked: "2026-12-22",
	},
	{
		Name: "opentofu", Description: "Plan and apply infrastructure from code",
		Spec: ToolSpec{
			Version: "1.13.11",
			Files: []ToolFile{
				{Arch: "amd64", Format: "tar.gz", Size: 35124664,
					URL:    "https://github.com/opentofu/opentofu/releases/download/v1.13.11/tofu_1.13.11_linux_amd64.tar.gz",
					SHA256: "a1a6709a90d0e83a8ad8108df9a1aeec7e9d33127670e5a4ccbe244125a79e44"},
				{Arch: "arm64", Format: "tar.gz", Size: 31325495,
					URL:    "https://github.com/opentofu/opentofu/releases/download/v1.13.11/tofu_1.13.11_linux_arm64.tar.gz",
					SHA256: "f161e2190a1b1c743748bc73acb2a0d9f139e01334d10fbf5213ced0cf7484aa"},
			},
			Programs:  []ToolProgram{{Name: "tofu", Path: "tofu"}},
			Published: time.Date(2026, 11, 30, 15, 11, 5, 0, time.UTC),
			Hosts:     []string{"registry.opentofu.org"},
		},
		Released: "2026-11-30", Checked: "2026-12-22",
	},
	{
		Name: "sops", Description: "Edit and decrypt secret files",
		Spec: ToolSpec{
			Version: "3.13.3",
			Files: []ToolFile{
				{Arch: "amd64", Format: "bare", Size: 52121762,
					URL:    "https://github.com/getsops/sops/releases/download/v3.13.3/sops-v3.13.3.linux.amd64",
					SHA256: "e5bec3346a873ae91d871550f3e698c1aad962aff462a080e40f25fde17fef6b"},
				{Arch: "arm64", Format: "bare", Size: 48300194,
					URL:    "https://github.com/getsops/sops/releases/download/v3.13.3/sops-v3.13.3.linux.arm64",
					SHA256: "53b0abacd38ef1b12a66d6c100956691b9cefce018d91f81e73ddf7438b94d77"},
			},
			Programs:  []ToolProgram{{Name: "sops", Path: "sops"}},
			Published: time.Date(2026, 7, 23, 5, 27, 57, 0, time.UTC),
		},
		Released: "2026-07-23", Checked: "2026-12-22",
	},
	{
		Name: "gitleaks", Description: "Find secrets in files and git history",
		Spec: ToolSpec{
			Version: "8.30.1",
			Files: []ToolFile{
				{Arch: "amd64", Format: "tar.gz", Size: 8230402,
					URL:    "https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz",
					SHA256: "551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb"},
				{Arch: "arm64", Format: "tar.gz", Size: 7601421,
					URL:    "https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_arm64.tar.gz",
					SHA256: "e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080"},
			},
			Programs:  []ToolProgram{{Name: "gitleaks", Path: "gitleaks"}},
			Published: time.Date(2026, 3, 21, 2, 17, 58, 0, time.UTC),
		},
		Released: "2026-03-21", Checked: "2026-12-22",
	},
	// The archive without the Python it bundles, and without its install step,
	// which needs the network. Its programs run on the image's Python through
	// the wrapper. Before a bump, read the range in the new archive's bin/gcloud
	// and lib/googlecloudsdk/core/util/platforms.py.
	{
		Name: "gcloud", Description: "Manage Google Cloud from the command line",
		Spec: ToolSpec{
			Version: "595.0.0",
			Files: []ToolFile{
				{Arch: "amd64", Format: "tar.gz", Strip: 1, Size: 95783979,
					URL:    "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-595.0.0-linux-x86_64.tar.gz",
					SHA256: "74261a128caf8741c2b6aefff463cc452d2d39c0ece612b8d105a50526853134"},
				{Arch: "arm64", Format: "tar.gz", Strip: 1, Size: 91809508,
					URL:    "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-595.0.0-linux-arm.tar.gz",
					SHA256: "3b18e6179c79ec5b29b8adc4b8b4084f80c2d59cdd2d438bcc3cd0f960808895"},
			},
			Programs:  []ToolProgram{{Name: "gcloud", Path: "bin/gcloud"}, {Name: "gsutil", Path: "bin/gsutil"}, {Name: "bq", Path: "bin/bq"}},
			Published: time.Date(2026, 12, 8, 14, 26, 18, 0, time.UTC),
			Notice:    toolNoticeNoSignin,
			Env:       toolEnvGcloud,
			Exclude:   []string{"google-cloud-sdk/platform/bundledpythonunix"},
		},
		Released: "2026-12-08", Checked: "2026-12-22",
		PythonMin: "3.10", PythonMax: "3.14",
	},
}
