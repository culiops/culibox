package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// toolInfo describes one ARG <KEY>_VERSION pin. The version comes from the
// Dockerfile; this is what the Dockerfile says only in comments.
type toolInfo struct {
	Name   string // what a user types or installs
	Kind   string // "tool" or "MCP server"
	Source string // where the build downloads it from
	Verify string // how the build checks the download
}

const (
	sha256Arch = "sha256 per arch, pinned"
	npmPin     = "version pin only: npm checks the registry's integrity, no hash is pinned here, and its dependencies resolve at build time"
	npmBundled = "version pin only: npm checks the registry's integrity, no hash is pinned here; its dependencies are bundled in the package, nothing else resolves"
)

// tools is keyed by the ARG name without _VERSION. TestEveryVersionArgIsDescribed
// keeps it equal to the Dockerfile's ARGs, both ways.
var tools = map[string]toolInfo{
	"ABDUCO":             {"abduco", "tool", "github.com/martanne/abduco release tarball", "sha256, pinned; built from source in a separate stage, only the binary is copied"},
	"AWSCLI":             {"aws (AWS CLI v2)", "tool", "awscli.amazonaws.com", sha256Arch},
	"TERRAFORM":          {"terraform", "tool", "releases.hashicorp.com", sha256Arch + ", taken from HashiCorp's signed SHA256SUMS"},
	"GO":                 {"go", "tool", "go.dev/dl", sha256Arch},
	"PLAYWRIGHT_MCP":     {"@playwright/mcp (with Debian chromium)", "MCP server", "npm registry", npmPin},
	"KUBECTL":            {"kubectl", "tool", "dl.k8s.io", sha256Arch},
	"HELM":               {"helm", "tool", "get.helm.sh", sha256Arch},
	"KUBECONFORM":        {"kubeconform", "tool", "github.com/yannh/kubeconform releases", sha256Arch},
	"STERN":              {"stern", "tool", "github.com/stern/stern releases", sha256Arch},
	"YQ":                 {"yq", "tool", "github.com/mikefarah/yq releases", sha256Arch},
	"SHELLCHECK":         {"shellcheck", "tool", "github.com/koalaman/shellcheck releases", sha256Arch + " (GitHub asset digest)"},
	"JSONNET":            {"jsonnet, jsonnetfmt", "tool", "github.com/google/go-jsonnet releases", sha256Arch},
	"DUCKDB":             {"duckdb", "tool", "github.com/duckdb/duckdb releases", sha256Arch + " (GitHub asset digest)"},
	"S5CMD":              {"s5cmd", "tool", "github.com/peak/s5cmd releases", sha256Arch},
	"TFLINT":             {"tflint", "tool", "github.com/terraform-linters/tflint releases", sha256Arch},
	"TFLINT_RULESET_AWS": {"tflint-ruleset-aws", "tool", "github.com/terraform-linters/tflint-ruleset-aws releases", sha256Arch},
	"TFENV":              {"tfenv", "tool", "github.com/tfutils/tfenv source tarball", "sha256, pinned; `tfenv install` checks HashiCorp's signature with a fingerprint-pinned key"},
	"GH":                 {"gh", "tool", "github.com/cli/cli releases", sha256Arch},
	"GRAFANA_MCP":        {"mcp-grafana", "MCP server", "github.com/grafana/mcp-grafana releases", sha256Arch},
	"NPM":                {"npm (replaces the base image's)", "tool", "npm registry", npmBundled},
	"SENTRY_MCP":         {"@sentry/mcp-server", "MCP server", "npm registry", npmBundled},
	"MCP_ATLASSIAN":      {"mcp-atlassian", "MCP server", "PyPI", "pip hash lock per arch (--require-hashes, wheels only)"},
	"CLAUDE_CODE":        {"Claude Code (@anthropic-ai/claude-code)", "tool", "npm registry", npmPin},
}

// instructions joins backslash-continued lines into one instruction each and
// drops comment lines (the same rules as docker/culibox's tests).
func instructions(dockerfile []byte) []string {
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(string(dockerfile), "\n") {
		trimmed := strings.TrimSpace(line)
		if cur.Len() == 0 && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
			continue
		}
		if strings.HasSuffix(trimmed, "\\") {
			cur.WriteString(strings.TrimSuffix(trimmed, "\\"))
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(trimmed)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

var (
	fromRe    = regexp.MustCompile(`^FROM (\S+)@sha256:([0-9a-f]{64})`)
	versionRe = regexp.MustCompile(`^ARG ([A-Z0-9_]+)_VERSION=(\S+)$`)
)

type pin struct{ key, version string }

type inventory struct {
	baseImage, baseDigest string
	pins                  []pin
	apt                   []string
	mcp                   []string
}

func parse(dockerfile []byte) (inventory, error) {
	var inv inventory
	ins := instructions(dockerfile)
	final := 0
	for i, in := range ins {
		if m := fromRe.FindStringSubmatch(in); m != nil {
			inv.baseImage, inv.baseDigest, final = m[1], m[2], i
		}
		if m := versionRe.FindStringSubmatch(in); m != nil {
			inv.pins = append(inv.pins, pin{m[1], m[2]})
		}
	}
	if inv.baseDigest == "" {
		return inv, errors.New("no FROM pinned by sha256 digest")
	}
	for _, in := range ins[final:] {
		if strings.HasPrefix(in, "RUN ") && strings.Contains(in, "apt-get install") {
			pkgs := aptPackages(in)
			if len(pkgs) == 0 {
				return inv, fmt.Errorf("cannot read the packages of %.80q: list them after --no-install-recommends", in)
			}
			inv.apt = append(inv.apt, pkgs...)
		}
		if strings.Contains(in, "printf") && strings.Contains(in, "/etc/agent-box/mcp.json") {
			names, err := mcpServers(in)
			if err != nil {
				return inv, err
			}
			inv.mcp = names
		}
	}
	sort.Strings(inv.apt)
	inv.apt = slices.Compact(inv.apt)
	return inv, nil
}

// aptPackages returns the words after --no-install-recommends, up to the next &&.
func aptPackages(run string) []string {
	var out []string
	words := strings.Fields(run)
	for i, w := range words {
		if w != "--no-install-recommends" {
			continue
		}
		for _, p := range words[i+1:] {
			if p == "&&" {
				break
			}
			out = append(out, p)
		}
	}
	return out
}

func mcpServers(printf string) ([]string, error) {
	i, j := strings.Index(printf, "'{"), strings.LastIndex(printf, "}'")
	if i < 0 || j < i {
		return nil, errors.New("no quoted JSON in the mcp.json printf")
	}
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(printf[i+1:j+1]), &doc); err != nil {
		return nil, fmt.Errorf("mcp.json payload: %w", err)
	}
	var names []string
	for k := range doc.MCPServers {
		names = append(names, k)
	}
	sort.Strings(names)
	return names, nil
}

// Render returns docs/BOX-IMAGE.md for the given Dockerfile.
func Render(dockerfile []byte) (string, error) {
	inv, err := parse(dockerfile)
	if err != nil {
		return "", err
	}
	var missing []string
	for _, p := range inv.pins {
		if _, ok := tools[p.key]; !ok {
			missing = append(missing, p.key)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("no tools entry for ARG %s_VERSION: describe it in tools/boximage-doc/inventory.go", strings.Join(missing, "_VERSION, ARG "))
	}

	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("# What is in the box image\n\n")
	w("<!-- Generated by `go run ./tools/boximage-doc -w` from docker/culibox/Dockerfile. Do not edit by hand. -->\n\n")
	w("Every boxed session runs in this image (`ghcr.io/culiops/culibox`). This page lists what it ships, at which\n")
	w("version, where each piece comes from and how the build checks it. It is generated from the Dockerfile, and a\n")
	w("test fails when the two drift apart.\n\n")

	w("## Base image\n\n")
	w("`%s`, pinned by digest `sha256:%s`.\n", inv.baseImage, inv.baseDigest)
	w("It carries Node.js and the Debian packages of the base itself, which change only when this digest is\n")
	w("bumped. npm comes from its own pin (below). CuliBox starts a box with `/bin/sleep`, starts each session\n")
	w("with `/bin/sh` and runs the node at `/usr/local/bin/node` for its safety checks, so a custom `box_image`\n")
	w("must provide all three at those paths. CuliBox runs its safety checks as a separate user (uid 65534, or\n")
	w("65533 when CuliBox itself runs as 65534) that the agent cannot reach, so `/usr/local/bin/node` must be\n")
	w("runnable by any user. The check of a box that is already running (after a CuliBox restart) uses a fresh\n")
	w("container from the same image, started with `--read-only` and `--cap-drop=ALL` as that user, so the image\n")
	w("must run that way too.\n\n")

	w("## Pinned tools and MCP servers\n\n")
	w("| Tool | Version | Kind | Source | Checked by |\n|---|---|---|---|---|\n")
	for _, p := range inv.pins {
		t := tools[p.key]
		w("| %s | %s | %s | %s | %s |\n", t.Name, p.version, t.Kind, t.Source, t.Verify)
	}
	w("\n")

	w("## Debian packages\n\n")
	w("The packages the Dockerfile installs by name. Their dependencies (Chromium pulls in many libraries) and the\n")
	w("base image's own packages are not listed here; the scans below cover them.\n\n")
	w("Installed with apt from Debian's signed bookworm and bookworm-security archives. The archive is live, not a\n")
	w("snapshot, so each package is at the version Debian served when its image layer was last built. Layers are\n")
	w("cached between builds, so a Debian fix (Chromium's, for one) reaches the image when that layer is rebuilt: a\n")
	w("base digest bump rebuilds every layer.\n\n")
	for i, p := range inv.apt {
		if i > 0 {
			w(", ")
		}
		w("`%s`", p)
	}
	w("\n\n")

	w("## MCP servers the image declares\n\n")
	w("Declared for every session in `/etc/agent-box/mcp.json`:\n\n| Server |\n|---|\n")
	for _, m := range inv.mcp {
		w("| `%s` |\n", m)
	}
	w("\nThe other MCP servers in the table above need a URL or a token, so a session declares one only when it binds\n")
	w("a credential for it.\n\n")

	w("## Services\n\nNone. The image runs no daemon: a box runs `sleep infinity` and the processes a session starts.\n\n")

	w("## Go and the race detector\n\n")
	w("`gcc` and `libc6-dev` are in the image so the race detector works, and `CGO_ENABLED=0` stays the default so\n")
	w("Go builds stay static, as they were with no compiler. Ask for cgo when you need it:\n\n")
	w("```\nCGO_ENABLED=1 go test -race ./...\n```\n\n")

	w("## Vulnerability scans\n\n")
	w("- Every image build scans both architectures with a pinned Grype and puts the findings in the box-image\n")
	w("  workflow's job summary.\n")
	w("- A weekly workflow (box-image-scan) scans the `base` image and the one the latest release pins, and keeps\n")
	w("  one issue open, titled \"Box image: vulnerabilities with a fix\", while a HIGH or CRITICAL finding has a fix.\n")
	w("- Accepted findings are listed in `scripts/ci/image-scan-accepted.txt`, each with a date and a reason, and\n")
	w("  stop counting as accepted 180 days after that date.\n\n")
	w("Fail policy: report only for now. Once a first baseline has been reviewed, an image build will fail on a\n")
	w("CRITICAL finding that has a fix and is not accepted, and publishing will wait for the scan.\n")

	w("\n## Build provenance\n\n")
	w("Each index published from #356 (December 2026) on has a build-provenance attestation, made by the box-image\n")
	w("workflow and stored in GitHub's attestation store (the registry index still holds only the two architecture\n")
	w("manifests); earlier ones have none. Check one by hand with the GitHub CLI, pinning the signer:\n\n")
	w("```\ngh attestation verify oci://ghcr.io/culiops/culibox@sha256:<digest> --repo culiops/culibox \\\n")
	w("  --cert-identity https://github.com/culiops/culibox/.github/workflows/box-image.yml@refs/heads/main \\\n")
	w("  --deny-self-hosted-runners\n```\n\n")
	w("`box setup` checks it, and `culibox init` runs `box setup`. It checks the image it would pin: the digest built\n")
	w("into the binary, and an explicit `box_image` of the form `ghcr.io/culiops/culibox@sha256:<digest>` that it has to\n")
	w("pull. The check passes when GitHub's attestation store holds, for that index digest, build provenance that\n")
	w("verifies against Sigstore's public-good trust root and was signed by the box-image workflow on `main` of\n")
	w("`culiops/culibox` (the policy pins the repository's and its owner's numeric IDs as well as the name), run on a\n")
	w("GitHub-hosted runner. One passing attestation is enough. A failed check fails\n")
	w("`box setup`: it never falls back to a local build, and it never tags or pulls the image. The `FAIL image:` line\n")
	w("names the step to take.\n\n")
	w("Every check needs the network, because it asks two hosts:\n\n")
	w("- `api.github.com`, anonymously (no token), for the attestations of the digest. GitHub allows 60 anonymous\n")
	w("  requests an hour per address; a check that hits the limit says about how long to wait, when GitHub reports it.\n")
	w("- `tuf-repo-cdn.sigstore.dev`, for Sigstore's trust metadata. The metadata is cached in `sigstore-tuf/` in the data\n")
	w("  directory, which saves some of the downloads. In this release the check still contacts the mirror every time, so\n")
	w("  there is no offline check.\n\n")
	w("What `box setup` does not check:\n\n")
	w("- An image that is already present and usable is not checked again. That covers the default name\n")
	w("  (`culiops/culibox:base`) when it is current, an explicit `box_image` that is already here, an image set up by a\n")
	w("  CuliBox from before #356, and an image pinned once with `-allow-unverified-image`.\n")
	w("- An explicit `box_image` that is a tag, or names another repository, is not checked. Only a digest of\n")
	w("  `ghcr.io/culiops/culibox` is.\n")
	w("- The SBOM. `box setup` checks the build provenance, not the SBOM.\n\n")
	w("An image published before #356 has no attestation. An explicit `box_image` pinned to one fails when it has to be\n")
	w("pulled again, and the line says which `box_image` to set instead when it knows a current published image.\n\n")
	w("To go ahead without the check for one run, add the flag `-allow-unverified-image` to `culibox box setup` or\n")
	w("`culibox init`. It is never saved in the config. It prints a `WARN image:` line that says the image is used\n")
	w("without checking its build provenance. For the default image, `box setup` still prints its `pin this instance`\n")
	w("line after an override run, with \"(not checked)\" at its end. An image pinned this way stays unchecked until it is pulled again without the\n")
	w("flag.\n\n")
	w("A tag release makes the same check on the image its binaries carry and fails if it does not pass. That check is\n")
	w("anonymous too. GitHub-hosted runners share addresses, so the 60-an-hour limit can be used up by other jobs: re-run\n")
	w("the release job after the reset time the log gives.\n")

	w("\n## SBOM\n\n")
	w("Each architecture image published from #356 (December 2026) on normally has an SBOM: one SPDX 2.3 JSON\n")
	w("document per architecture image, not one for the index. The pinned Syft makes it, the box-image workflow\n")
	w("attests it, and it is stored in GitHub's attestation store. Earlier images have none. It lists the packages,\n")
	w("each with its version, its package URL where Syft finds one, and the files it was found in, but not every file a\n")
	w("package installs: that list made the SBOM larger than the 16 MB an attestation can carry.\n\n")
	w("An SBOM is not guaranteed. The `sbom` job needs only the build, so it runs alongside the job that publishes the\n")
	w("index, and the job that attests the SBOM runs after publishing. Publishing waits for neither. If Syft fails, an\n")
	w("architecture's SBOM is missing, or an SBOM is over 16 MB, the image stays published without one, and nothing\n")
	w("retries it: a re-run is manual. So a failed check of the SBOM of a recent digest means \"not attested\", not\n")
	w("necessarily tampering.\n\n")
	w("List the architecture digests of an index with Docker:\n\n")
	w("```\ndocker buildx imagetools inspect ghcr.io/culiops/culibox@sha256:<index digest>\n```\n\n")
	w("The output lists one manifest per architecture, each with its own digest. Check the SBOM of one, pinning the signer:\n\n")
	w("```\ngh attestation verify oci://ghcr.io/culiops/culibox@sha256:<digest> --repo culiops/culibox \\\n")
	w("  --predicate-type https://spdx.dev/Document/v2.3 \\\n")
	w("  --cert-identity https://github.com/culiops/culibox/.github/workflows/box-image.yml@refs/heads/main \\\n")
	w("  --deny-self-hosted-runners\n```\n\n")
	w("Add `--format json` to print the verification results. Each one holds the attested statement, and the SBOM is\n")
	w("that statement's `predicate`.\n\n")
	w("`box setup` checks the build provenance, not the SBOM: a missing or unverifiable SBOM never stops it.\n\n")
	w("The attestation shows which workflow published the SBOM. It does not show that the SBOM is complete.\n")
	return b.String(), nil
}
