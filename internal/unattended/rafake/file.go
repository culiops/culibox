package rafake

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// File is what the setup's Terraform file makes in AWS, read from its text and
// from nothing of the code that made it.
type File struct {
	ID      string
	CertPEM string
	Roles   []FileRole
	// The policy the file puts on the write role, "" when it has none.
	WriteRole, WritePolicyARN, WritePolicy string

	trust string
}

// FileRole is one app role and its one policy.
type FileRole struct{ Name, App, Policy string }

var (
	fileIDRE    = regexp.MustCompile(`agentbox-apps-([0-9a-f]{8})`)
	fileAcctRE  = regexp.MustCompile(`allowed_account_ids = \["(\d{12})"\]`)
	fileRoleRE  = regexp.MustCompile(`(?s)"(agentbox-app-[^"]+)" = \{\s+app = "([^"]+)"\s+actions = \[(.*?)\]`)
	fileTextRE  = regexp.MustCompile(`"[^"]+"`)
	fileWriteRE = regexp.MustCompile(`role       = "([^"]+)"`)
)

// ReadFile reads the file as terraform apply would use it, with only_from empty.
func ReadFile(text string) (File, error) {
	id, acct := fileIDRE.FindStringSubmatch(text), fileAcctRE.FindStringSubmatch(text)
	from, to := strings.Index(text, "-----BEGIN"), strings.Index(text, "-----END CERTIFICATE-----")
	_, rest, ok := strings.Cut(text, "assume_role_policy = <<-JSON\n")
	trust, _, ok2 := strings.Cut(rest, "\n  JSON\n")
	if id == nil || acct == nil || from < 0 || to < 0 || !ok || !ok2 {
		return File{}, errors.New("this is not the setup's file")
	}
	f := File{ID: id[1], trust: trust}
	for l := range strings.Lines(text[from:to] + "-----END CERTIFICATE-----\n") {
		f.CertPEM += strings.TrimLeft(l, " ")
	}
	for _, m := range fileRoleRE.FindAllStringSubmatch(text, -1) {
		f.Roles = append(f.Roles, FileRole{Name: m[1], App: m[2],
			Policy: `{"Statement":[{"Action":[` + strings.Join(fileTextRE.FindAllString(m[3], -1), ",") + `],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`})
	}
	if len(f.Roles) == 0 {
		return File{}, errors.New("no role in the file")
	}
	if _, rest, ok := strings.Cut(text, "policy      = <<-JSON\n"); ok {
		f.WritePolicy, _, _ = strings.Cut(rest, "\n  JSON\n")
		f.WritePolicyARN = "arn:aws:iam::" + acct[1] + ":policy/agentbox-app-trust-" + f.ID
		m := fileWriteRE.FindStringSubmatch(text)
		if m == nil {
			return File{}, errors.New("the file's policy is on no role")
		}
		f.WriteRole = m[1]
	}
	return f, nil
}

// Trust is the trust policy of an app's role, with the two values that Terraform
// fills in.
func (f File) Trust(anchorARN, app string) (string, error) {
	doc := strings.NewReplacer("${aws_rolesanywhere_trust_anchor.apps.arn}", anchorARN, "${each.value.app}", app).Replace(f.trust)
	if strings.Contains(doc, "${") {
		return "", fmt.Errorf("a value is not filled in: %s", doc)
	}
	return doc, nil
}
