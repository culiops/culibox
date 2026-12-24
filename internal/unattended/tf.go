package unattended

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
)

// tfMaxRoles bounds one file: more is a mistake, not a set of apps.
const tfMaxRoles = 40

// IAM takes at most tfMaxInline characters of inline policy on a role, white
// space not counted. File leaves tfOnlyFromRoom of them for only_from, which a
// person adds later; Terraform checks the sum before it changes anything.
const (
	tfMaxInline    = 10240
	tfOnlyFromRoom = 1000
)

var (
	tfAccountRE = regexp.MustCompile(`^[0-9]{12}$`)
	// tfRoleNameRE is IAM's own rule for a role name.
	tfRoleNameRE = regexp.MustCompile(`^[A-Za-z0-9_+=,.@-]{1,64}$`)
)

// AppRole is one role of the file: an app, and every AWS action the role lets
// it call. Two projects that approved different actions for one app make two.
type AppRole struct {
	App     string
	Actions []string
}

// Name is the role's name in AWS for the setup id. It holds the id, so two
// setups in one account never share a role, and a hash of the whole app name
// and the sorted actions, so another list is another role.
func (r AppRole) Name(id string) string {
	sum := sha256.Sum256([]byte(r.App + "\n" + strings.Join(r.sorted().Actions, "\n")))
	return "agentbox-app-" + r.App[:min(len(r.App), 32)] + "-" + id + "-" + hex.EncodeToString(sum[:4])
}

// sorted is the role with its actions in order, each once.
func (r AppRole) sorted() AppRole {
	r.Actions = slices.Clone(r.Actions)
	slices.Sort(r.Actions)
	r.Actions = slices.Compact(r.Actions)
	return r
}

// policySize is the length of the role's policy without only_from, as Terraform
// writes it: no white space.
func (r AppRole) policySize() int {
	const around = `{"Statement":[{"Action":[],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`
	return len(around) + len(`""`)*len(r.Actions) + len(strings.Join(r.Actions, ","))
}

// FileInput is what the AWS file is made of.
type FileInput struct {
	ID        string // the setup's 8 random hex digits, in every name
	Partition string // aws, aws-cn or aws-us-gov
	Account   string
	Region    string
	CertPEM   string // CuliBox's certificate, exactly as CA.CertPEM writes it
	WriteRole string // ARN of the connection's write role, "" when it has none
	Roles     []AppRole
}

// File is the Terraform file a person applies once: what lets the apps read
// AWS with nobody signed in, and what keeps a write window from changing that.
// The same input, in any order, gives the same bytes.
//
// Every value is checked against a rule that leaves no room for a quote, a line
// end or a Terraform expression, so none is escaped. An action must pass
// awsprobe.AppRead: these roles have no session policy behind them.
func File(in FileInput) (string, error) {
	roles, err := in.check()
	if err != nil {
		return "", fmt.Errorf("the AWS file: %w", err)
	}
	d := tfData{FileInput: in, Roles: roles}
	if in.WriteRole != "" {
		d.WriteRoleName = tfRoleName(in.WriteRole)
		d.TrustPolicy = trustPolicyJSON(TrustNeed{Partition: in.Partition, Account: in.Account, PolicyARN: d.TrustPolicyARN()})
	}
	var b strings.Builder
	if err := tfTemplate.Execute(&b, d); err != nil {
		return "", fmt.Errorf("the AWS file: %w", err)
	}
	return b.String(), nil
}

// check refuses what does not belong in the file, and returns its roles: by
// name, each once, with their actions in order.
func (in FileInput) check() ([]tfRole, error) {
	if !idRE.MatchString(in.ID) {
		return nil, fmt.Errorf("the setup id %q is not 8 hex digits", in.ID)
	}
	if !trustPartitionOK(in.Partition) {
		return nil, fmt.Errorf("%q is not an AWS partition", in.Partition)
	}
	if !tfAccountRE.MatchString(in.Account) {
		return nil, fmt.Errorf("%q is not an AWS account id", in.Account)
	}
	if err := awsscope.ValidRegion(in.Region); err != nil {
		return nil, err
	}
	if p := tfPartitionOf(in.Region); p != in.Partition {
		return nil, fmt.Errorf("the region %s is not in the AWS partition %s", in.Region, in.Partition)
	}
	if err := tfCheckCert(in.CertPEM); err != nil {
		return nil, err
	}
	if in.WriteRole != "" {
		if err := awsscope.ValidRoleARN(in.WriteRole); err != nil || !tfRoleNameRE.MatchString(tfRoleName(in.WriteRole)) {
			return nil, fmt.Errorf("the write role %q is not an IAM role ARN", in.WriteRole)
		}
		if awsscope.PartitionOf(in.WriteRole) != in.Partition || awsscope.AccountOf(in.WriteRole) != in.Account {
			return nil, fmt.Errorf("the write role %s is not in account %s", in.WriteRole, in.Account)
		}
	}
	if len(in.Roles) == 0 {
		return nil, errors.New("no app is turned on")
	}
	byName := map[string]AppRole{}
	var out []tfRole
	for _, r := range in.Roles {
		if !appRE.MatchString(r.App) {
			return nil, fmt.Errorf("%q is not an app name", r.App)
		}
		if len(r.Actions) == 0 {
			return nil, fmt.Errorf("the app %s has no AWS action", r.App)
		}
		for _, a := range r.Actions {
			if err := awsprobe.AppRead(a); err != nil {
				return nil, fmt.Errorf("the app %s: %w", r.App, err)
			}
		}
		r = r.sorted()
		if n := r.policySize(); n > tfMaxInline-tfOnlyFromRoom {
			return nil, fmt.Errorf("the app %s asks for %d AWS actions, which make a policy of %d characters; %d is the most CuliBox puts on one role",
				r.App, len(r.Actions), n, tfMaxInline-tfOnlyFromRoom)
		}
		name := r.Name(in.ID)
		if have, ok := byName[name]; ok {
			if have.App != r.App || !slices.Equal(have.Actions, r.Actions) {
				return nil, fmt.Errorf("two roles get the name %s", name)
			}
			continue
		}
		byName[name] = r
		out = append(out, tfRole{Name: name, AppRole: r})
	}
	if len(out) > tfMaxRoles {
		return nil, fmt.Errorf("%d roles; one file holds at most %d", len(out), tfMaxRoles)
	}
	slices.SortFunc(out, func(a, b tfRole) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// tfPartitionOf is the partition a region belongs to, "" for the isolated ones
// CuliBox does not work with.
func tfPartitionOf(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	case strings.Contains(region, "-iso"):
		return ""
	}
	return "aws"
}

// tfCheckCert accepts exactly one certificate of an authority and not a byte
// more, so that nothing else, a key least of all, ends up in the file.
func tfCheckCert(text string) error {
	bad := errors.New("the certificate is not one PEM certificate of an authority")
	block, _ := pem.Decode([]byte(text))
	if block == nil || block.Type != certBlock ||
		string(pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes})) != text {
		return bad
	}
	if c, err := x509.ParseCertificate(block.Bytes); err != nil || !c.IsCA {
		return bad
	}
	return nil
}

// tfRoleName is the name in a role ARN: what follows its path.
func tfRoleName(arn string) string { return arn[strings.LastIndex(arn, "/")+1:] }

type tfRole struct {
	Name string
	AppRole
}

type tfData struct {
	FileInput
	Roles         []tfRole // in place of FileInput.Roles
	WriteRoleName string
	TrustPolicy   string
}

// TrustPolicyARN is the ARN the policy for the write role will have. The policy
// names itself, so its text cannot read it from the resource.
func (d tfData) TrustPolicyARN() string {
	return "arn:" + d.Partition + ":iam::" + d.Account + ":policy/agentbox-app-trust-" + d.ID
}

var tfTemplate = template.Must(template.New("aws").Parse(`# CuliBox: lets your apps read AWS when nobody is signed in.
#
# Account {{.Account}}, region {{.Region}}, setup {{.ID}}.
#
# Put this file in a folder of its own and apply it with your own sign-in:
#   terraform init
#   terraform apply
# Keep the folder: Terraform needs its state to change or remove this later.
#
# What it adds, all under names that start with "agentbox-":
#   1. a trust anchor: AWS accepts certificates that this CuliBox signs
#   2. one role for each app and list of reads, which allows that list only
#   3. a profile: it opens those roles and no other, for 15 minutes at a time
{{- if .WriteRoleName}}
#   4. a policy on the write role {{.WriteRoleName}}: a write window
#      cannot change any of this
{{- end}}
#
# There is no secret in this file. The key stays with CuliBox.

terraform {
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 6.0" }
  }
}

provider "aws" {
  region              = "{{.Region}}"
  allowed_account_ids = ["{{.Account}}"]
}

variable "only_from" {
  type        = list(string)
  default     = []
  description = "Public address ranges the apps may call AWS from, for example [\"203.0.113.7/32\"]. Empty means any address."

  validation {
    condition     = alltrue([for range in var.only_from : can(cidrhost(range, 0))])
    error_message = "Write each entry as an address range, for example 203.0.113.7/32."
  }
}

# Each app role, and every AWS action it allows. All of them are reads.
locals {
  app_roles = {
{{- range .Roles}}
    "{{.Name}}" = {
      app = "{{.App}}"
      actions = [
{{- range .Actions}}
        "{{.}}",
{{- end}}
      ]
    }
{{- end}}
  }
}

# 1. The trust anchor. This is CuliBox's public certificate.
resource "aws_rolesanywhere_trust_anchor" "apps" {
  name    = "agentbox-apps-{{.ID}}"
  enabled = true

  source {
    source_type = "CERTIFICATE_BUNDLE"
    source_data {
      x509_certificate_data = <<-PEM
{{.IndentedCert}}
      PEM
    }
  }
}

# 2. The app roles. Each accepts only this trust anchor, and only the
#    certificate made for its own app.
resource "aws_iam_role" "app" {
  for_each = local.app_roles

  name        = each.key
  description = "CuliBox app ${each.value.app}, reads only, used when nobody is signed in."

  assume_role_policy = <<-JSON
{{.RoleTrust}}
  JSON
}

# The one policy of each role: its list of reads. With only_from set, the list
# works only from those addresses.
locals {
  app_reads = {
    for name, role in local.app_roles : name => jsonencode({
      Version = "2012-10-17"
      Statement = [merge(
        {
          Effect   = "Allow"
          Action   = role.actions
          Resource = "*"
        },
        { for key, value in { Condition = { IpAddress = { "aws:SourceIp" = var.only_from } } } : key => value if length(var.only_from) > 0 },
      )]
    })
  }
}

resource "aws_iam_role_policy" "app" {
  for_each = local.app_roles

  name   = "reads"
  role   = aws_iam_role.app[each.key].name
  policy = local.app_reads[each.key]

  lifecycle {
    precondition {
      condition     = length(local.app_reads[each.key]) <= {{.MaxInline}}
      error_message = "only_from is too long: with it, the policy of ${each.key} passes the {{.MaxInline}} characters AWS takes. Use fewer or wider address ranges."
    }
  }
}

# 3. The profile. A certificate opens a role only through a profile that lists it.
resource "aws_rolesanywhere_profile" "apps" {
  name             = "agentbox-apps-{{.ID}}"
  enabled          = true
  duration_seconds = 900
  role_arns        = [for role in aws_iam_role.app : role.arn]
}
{{if .WriteRoleName}}
# 4. What a write window may not do: change IAM Roles Anywhere, change a role or
#    a policy named agentbox-*, or take this policy off its role.
resource "aws_iam_policy" "app_trust" {
  name        = "agentbox-app-trust-{{.ID}}"
  description = "CuliBox: a write window cannot change what lets apps read AWS without a sign-in."
  policy      = <<-JSON
{{.TrustPolicy}}
  JSON
}

resource "aws_iam_role_policy_attachment" "app_trust" {
  role       = "{{.WriteRoleName}}"
  policy_arn = aws_iam_policy.app_trust.arn
}
{{end}}
# CuliBox finds these by itself. If it cannot, it asks for this output.
output "culibox_unattended" {
  value = jsonencode({
    id               = "{{.ID}}"
    account          = "{{.Account}}"
    region           = "{{.Region}}"
    trust_anchor_arn = aws_rolesanywhere_trust_anchor.apps.arn
    profile_arn      = aws_rolesanywhere_profile.apps.arn
    role_arns        = [for role in aws_iam_role.app : role.arn]
  })
}
`))

// IndentedCert is the certificate, moved in as far as the text around it.
func (d tfData) IndentedCert() string {
	return tfIndent(strings.TrimSuffix(d.CertPEM, "\n"), "      ")
}

// MaxInline is AWS's limit, for the check Terraform makes.
func (d tfData) MaxInline() int { return tfMaxInline }

// RoleTrust is the trust policy of the app roles. Terraform fills in the anchor
// and each role's app.
func (d tfData) RoleTrust() string {
	return roleTrustJSON("${aws_rolesanywhere_trust_anchor.apps.arn}", "${each.value.app}")
}

// roleTrustJSON is who may open an app's role: the Roles Anywhere service, for a
// certificate of this anchor that is made out to this app. Both conditions are
// needed: without the first another anchor of the account opens the role, without
// the second another app does.
func roleTrustJSON(anchorARN, app string) string {
	return tfJSON([]tfStatement{{
		Effect:    "Allow",
		Principal: map[string]string{"Service": "rolesanywhere.amazonaws.com"},
		Action:    []string{"sts:AssumeRole", "sts:TagSession", "sts:SetSourceIdentity"},
		Condition: map[string]map[string]string{
			"ArnEquals":    {"aws:SourceArn": anchorARN},
			"StringEquals": {"aws:PrincipalTag/x509Subject/CN": cnPrefix + app},
		},
	}})
}

type tfStatement struct {
	Sid       string `json:",omitempty"`
	Effect    string
	Principal map[string]string `json:",omitempty"`
	Action    any
	Resource  any                          `json:",omitempty"`
	Condition map[string]map[string]string `json:",omitempty"`
}

// tfJSON is a policy as text, moved in to stand in the Terraform file.
func tfJSON(statements []tfStatement) string {
	b, err := json.MarshalIndent(struct {
		Version   string
		Statement []tfStatement
	}{"2012-10-17", statements}, "  ", "  ")
	if err != nil {
		panic(err) // texts only
	}
	return "  " + string(b)
}

func tfIndent(s, by string) string { return by + strings.ReplaceAll(s, "\n", "\n"+by) }
