package awsscope

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type allowDoc struct {
	Version   string
	Statement []stmt
}

func parseAllow(t *testing.T, p string) allowDoc {
	t.Helper()
	var d allowDoc
	if err := json.Unmarshal([]byte(p), &d); err != nil {
		t.Fatalf("not JSON: %v: %s", err, p)
	}
	return d
}

// The allow-list is one Allow with the declared actions on "*", and then the
// same Deny blocks the investigate scope emits, so an app never exceeds its
// project's fences (R1/RC2). The Deny statements are compared with the
// investigate scope's own, not re-typed.
func TestAllowListPolicyExactActionsAndKeepsInvestigateDenies(t *testing.T) {
	s3Read := []string{"culishop-tfstate", "culishop-logs/AWSLogs/"}
	p, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage", "ce:GetDimensionValues"}, s3Read)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(p, "\n ") {
		t.Fatalf("policy not compact: %s", p)
	}
	d := parseAllow(t, p)
	if d.Version != "2012-10-17" || len(d.Statement) != 4 {
		t.Fatalf("want an Allow and the three investigate Deny blocks: %s", p)
	}
	var allow struct {
		Effect   string
		Action   []string
		Resource string
	}
	raw, _ := json.Marshal(d.Statement[0])
	if err := json.Unmarshal(raw, &allow); err != nil {
		t.Fatal(err)
	}
	if allow.Effect != "Allow" || allow.Resource != "*" ||
		!reflect.DeepEqual(allow.Action, []string{"ce:GetCostAndUsage", "ce:GetDimensionValues"}) {
		t.Fatalf("allow statement: %+v in %s", allow, p)
	}
	// The Deny blocks are exactly the investigate scope's, in order.
	inv, err := SessionPolicy("aws", s3Read)
	if err != nil {
		t.Fatal(err)
	}
	invDoc := parseAllow(t, inv)
	if !reflect.DeepEqual(d.Statement[1:], invDoc.Statement[1:]) {
		t.Fatalf("deny blocks differ from the investigate scope:\n got %s\nwant %s", p, inv)
	}
	for _, want := range []string{`"s3:GetObject"`, `"secretsmanager:GetSecretValue"`, `"kms:ViaService":"s3.*.amazonaws.com"`, `"NotResource":["arn:aws:s3:::culishop-tfstate/*"`} {
		if !strings.Contains(p, want) {
			t.Errorf("policy lacks %s: %s", want, p)
		}
	}
	// Only one Allow, and it never carries "*".
	for i, s := range d.Statement[1:] {
		if s.Effect != "Deny" {
			t.Errorf("statement %d is %s, want Deny", i+1, s.Effect)
		}
	}
	if strings.Contains(p, `"Action":"*"`) {
		t.Fatalf("an Allow of every action: %s", p)
	}
}

func TestAllowListOrdersAndDedupesActions(t *testing.T) {
	a, err := AllowListPolicy("aws", []string{"s3:ListBucket", "ce:GetCostAndUsage", "s3:ListBucket"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage", "s3:ListBucket"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("the same set must give the same text:\n%s\n%s", a, b)
	}
	if !strings.Contains(a, `"Action":["ce:GetCostAndUsage","s3:ListBucket"]`) {
		t.Fatalf("actions not sorted and unique: %s", a)
	}
}

func TestAllowListDoesNotChangeItsInput(t *testing.T) {
	in := []string{"s3:ListBucket", "ce:GetCostAndUsage"}
	if _, err := AllowListPolicy("aws", in, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(in, []string{"s3:ListBucket", "ce:GetCostAndUsage"}) {
		t.Fatalf("input reordered: %v", in)
	}
}

func TestAllowListRefusesWildcards(t *testing.T) {
	bad := []string{
		"*", "ce:*", "s3:Get*", "s3:?etObject", "*:GetObject", "ce:Get*Usage", "ce:GetCostAndUsage*",
		"", " ", "ce:GetCostAndUsage ", " ce:GetCostAndUsage", "ce: GetCostAndUsage", "ce:Get CostAndUsage",
		"ce", "ce:", ":GetCostAndUsage", "ce:Get:Cost", "ce:GetCostAndUsage\n", "ce:Get\tCost",
		"CE:Get*", "ec2:Describe${aws:username}", "ce:Get/Cost",
	}
	for _, a := range bad {
		for _, list := range [][]string{{a}, {"ce:GetCostAndUsage", a}} {
			if p, err := AllowListPolicy("aws", list, nil); err == nil {
				t.Errorf("%q accepted: %s", a, p)
			} else if !strings.Contains(err.Error(), "allow-list") {
				t.Errorf("%q: error does not name the allow-list: %v", a, err)
			}
		}
	}
	if p, err := AllowListPolicy("aws", nil, nil); err == nil {
		t.Errorf("no action accepted: %s", p)
	}
	if p, err := AllowListPolicy("aws", []string{}, nil); err == nil {
		t.Errorf("empty list accepted: %s", p)
	}
	for _, ok := range []string{"ce:GetCostAndUsage", "s3:ListBucket", "ec2:DescribeInstances", "cost-optimization-hub:ListRecommendations"} {
		if _, err := AllowListPolicy("aws", []string{ok}, nil); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// A refusal names the action, so the manifest author sees which one.
	_, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage", "s3:Get*"}, nil)
	if err == nil || !strings.Contains(err.Error(), "s3:Get*") {
		t.Fatalf("error must name the action: %v", err)
	}
}

func TestAllowListRefusesBadPartition(t *testing.T) {
	for _, part := range []string{"", "aws:s3:::*", "*", "AWS", "aws\n"} {
		if p, err := AllowListPolicy(part, []string{"ce:GetCostAndUsage"}, nil); err == nil {
			t.Errorf("partition %q accepted: %s", part, p)
		}
	}
}

func TestAllowListRefusesBadS3Entry(t *testing.T) {
	if p, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage"}, []string{"bad*"}); err == nil {
		t.Fatalf("invalid s3_read entry accepted: %s", p)
	}
}

// An over-size policy gets its own text: it names the app's actions and the
// limit, and does not talk about the s3_read allowlist alone.
func TestAllowListSizeCheck(t *testing.T) {
	var many []string
	for i := 0; i < 120; i++ {
		many = append(many, "ec2:DescribeThing"+strings.Repeat("X", 5)+string(rune('A'+i%26))+string(rune('a'+i/26)))
	}
	_, err := AllowListPolicy("aws", many, nil)
	if err == nil {
		t.Fatal("an over-size policy was accepted")
	}
	msg := err.Error()
	for _, want := range []string{"allow-list", "2048", "120 action", "fewer"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if strings.Contains(msg, "the s3_read allowlist makes") || strings.Contains(msg, "the elevated") {
		t.Errorf("error uses the investigate wording: %v", err)
	}
	// The same size problem arrives from the s3_read side: the fixed Deny
	// blocks and a long s3_read take room from the actions.
	var buckets []string
	for i := 0; i < 40; i++ {
		buckets = append(buckets, "bucket-number-"+strings.Repeat("x", 20)+"/prefix/")
	}
	if _, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage"}, buckets); err == nil || !strings.Contains(err.Error(), "allow-list") {
		t.Fatalf("a long s3_read must refuse with the allow-list text: %v", err)
	}
	// Just under the limit works: the check is on length, not on count.
	p, err := AllowListPolicy("aws", many[:20], nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > MaxPolicyChars {
		t.Fatalf("accepted %d chars", len(p))
	}
}

// How many typical actions fit beside the fixed Deny blocks (H2 measures the
// real PackedPolicySize on the host).
func TestAllowListFourActionsFit(t *testing.T) {
	p, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage", "ce:GetDimensionValues", "ce:GetTags", "ce:GetCostForecast"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > MaxPolicyChars {
		t.Fatalf("%d chars", len(p))
	}
}

// With no s3_read the S3 object-read Deny covers every resource (Resource
// "*", no NotResource): an app on a project with no s3_read reads no object
// (D3 review m1).
func TestAllowListS3DenyCoversEverythingWithoutS3Read(t *testing.T) {
	for _, s3Read := range [][]string{nil, {}} {
		p, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage"}, s3Read)
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Statement []map[string]any
		}
		if err := json.Unmarshal([]byte(p), &d); err != nil {
			t.Fatal(err)
		}
		if len(d.Statement) != 4 {
			t.Fatalf("statements: %s", p)
		}
		s3 := d.Statement[1]
		acts, _ := s3["Action"].([]any)
		if s3["Effect"] != "Deny" || s3["Resource"] != "*" || s3["NotResource"] != nil ||
			!slices.Contains(acts, any("s3:GetObject")) || !slices.Contains(acts, any(s3ExpressSession)) {
			t.Fatalf("s3_read %v: S3 deny %v, want Resource \"*\" and no NotResource: %s", s3Read, s3, p)
		}
	}
}

// DeniedByScope names exactly the actions the allow-list policy's Deny blocks
// carry, in any case, and nothing an app may declare.
func TestDeniedByScopeIsTheDenyBlocks(t *testing.T) {
	p, err := AllowListPolicy("aws", []string{"ce:GetCostAndUsage"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var d struct{ Statement []map[string]any }
	if err := json.Unmarshal([]byte(p), &d); err != nil {
		t.Fatal(err)
	}
	var denied []string
	for _, s := range d.Statement[1:] {
		switch a := s["Action"].(type) {
		case string:
			denied = append(denied, a)
		case []any:
			for _, x := range a {
				denied = append(denied, x.(string))
			}
		}
	}
	if len(denied) < 15 {
		t.Fatalf("deny actions %q", denied)
	}
	// Some denies are written as a pattern (actionPacks): every action it names
	// in AWS's catalog is denied by scope.
	var named []string
	for _, p := range denied {
		got := expandCatalog(t, p)
		if len(got) == 0 {
			t.Errorf("deny %q names no action in the catalog", p)
		}
		named = append(named, got...)
	}
	for _, a := range named {
		if !DeniedByScope(a) || !DeniedByScope(strings.ToLower(a)) {
			t.Errorf("DeniedByScope(%q) = false", a)
		}
	}
	for _, a := range []string{"ce:GetCostAndUsage", "ce:GetTags", "s3:ListBucket", "kms:Encrypt", "sts:GetCallerIdentity", "s3:GetObjectTagging"} {
		if DeniedByScope(a) {
			t.Errorf("DeniedByScope(%q) = true", a)
		}
	}
}

// identityRefused is every identity-service action the class rule must refuse
// (I2): the slice D review's examples, the role-chaining and token calls, the
// af28da2e list, and reads not named Get/List/Describe (refused by design;
// add them explicitly if an app ever needs one).
var identityRefused = []string{
	// Long-lived credentials and widened roles the review found past the list.
	"iam:UploadSSHPublicKey", "iam:ResetServiceSpecificCredential", "iam:UploadSigningCertificate",
	"iam:DeleteRolePermissionsBoundary", "iam:PutRolePermissionsBoundary", "iam:DetachRolePolicy", "iam:DeleteRolePolicy",
	"iam:CreateOpenIDConnectProvider", "iam:CreateSAMLProvider", "iam:CreateVirtualMFADevice", "iam:EnableMFADevice",
	"sso:CreateAccountAssignment", "sso:PutInlinePolicyToPermissionSet", "identitystore:CreateGroupMembership",
	"organizations:CreateAccount", "organizations:AttachPolicy", "organizations:InviteAccountToOrganization",
	"sso-directory:CreateUser", "rolesanywhere:CreateTrustAnchor", "rolesanywhere:CreateProfile",
	"cognito-idp:AdminSetUserPassword", "cognito-identity:SetIdentityPoolRoles", "cognito-sync:SetIdentityPoolConfiguration",
	// The af28da2e list.
	"iam:CreateAccessKey", "iam:UpdateAccessKey", "iam:CreateLoginProfile", "iam:UpdateLoginProfile",
	"iam:CreateServiceSpecificCredential", "iam:PutRolePolicy", "iam:AttachRolePolicy", "iam:UpdateAssumeRolePolicy",
	"iam:PutUserPolicy", "iam:AttachUserPolicy", "iam:PutGroupPolicy", "iam:AttachGroupPolicy", "iam:AddUserToGroup",
	"iam:CreatePolicyVersion", "iam:SetDefaultPolicyVersion", "iam:PassRole", "iam:CreateRole", "iam:CreateUser",
	// sts is exact: nothing but GetCallerIdentity and GetAccessKeyInfo.
	"sts:AssumeRole", "sts:AssumeRoleWithWebIdentity", "sts:AssumeRoleWithSAML", "sts:AssumeRoot",
	"sts:GetFederationToken", "sts:GetSessionToken", "sts:GetWebIdentityToken", "sts:GetServiceBearerToken",
	"sts:DecodeAuthorizationMessage", "sts:TagSession", "sts:SetSourceIdentity",
	// Get-named, but hand out credentials or tokens (refused by name).
	"cognito-identity:GetCredentialsForIdentity", "cognito-identity:GetOpenIdToken",
	"cognito-identity:GetOpenIdTokenForDeveloperIdentity", "cognito-idp:GetTokensFromRefreshToken", "sso:GetRoleCredentials",
	// Describe/Get/List-named, but return a client secret (refused by name).
	"cognito-idp:DescribeUserPoolClient", "cognito-idp:DescribeIdentityProvider",
	"cognito-idp:GetIdentityProviderByIdentifier", "cognito-idp:ListUserPoolClientSecrets",
	"sso-oauth:CreateToken", "sso-oauth:CreateTokenWithIAM", "sso-oauth:RegisterClient", "sso-oauth:StartDeviceAuthorization",
	// Reads not named Get/List/Describe.
	"iam:GenerateCredentialReport", "iam:GenerateServiceLastAccessedDetails",
	"iam:SimulatePrincipalPolicy", "iam:SimulateCustomPolicy",
}

// identityAllowed: reads in the identity services, the two sts calls, and
// every other service (bounded by the allow-list, not by this rule).
var identityAllowed = []string{
	"sts:GetCallerIdentity", "sts:GetAccessKeyInfo",
	"iam:GetRole", "iam:ListRoles", "iam:ListAccessKeys", "iam:GetCredentialReport",
	"organizations:ListAccounts", "organizations:DescribeOrganization",
	"sso:ListPermissionSets", "sso:DescribePermissionSet", "identitystore:DescribeUser",
	"cognito-idp:ListUserPools", "rolesanywhere:ListTrustAnchors",
	"cognito-identity:DescribeIdentityPool", "cognito-identity:ListIdentityPools", "sso:GetPermissionSet",
	"cognito-idp:DescribeUserPool", "cognito-idp:ListUserPoolClients", "cognito-idp:ListIdentityProviders",
	"ce:GetCostAndUsage", "ce:GetTags", "ce:GetCostForecast", "ec2:DescribeInstances",
}

// In identity services a step may only read (Get, List, Describe), and in sts
// only GetCallerIdentity and GetAccessKeyInfo, in any case (I2).
func TestIdentityActionAllowed(t *testing.T) {
	for _, a := range identityRefused {
		for _, v := range []string{a, strings.ToLower(a), strings.ToUpper(a[:1]) + a[1:]} {
			if IdentityActionAllowed(v) {
				t.Errorf("IdentityActionAllowed(%q) = true, want refused", v)
			}
		}
	}
	for _, a := range identityAllowed {
		for _, v := range []string{a, strings.ToLower(a)} {
			if !IdentityActionAllowed(v) {
				t.Errorf("IdentityActionAllowed(%q) = false, want allowed", v)
			}
		}
	}
	// The words promise the one sts call an app gets: awsprobe.AppRead refuses
	// the other one this rule lets through.
	if !strings.Contains(IdentityRule, "sts:GetCallerIdentity") || strings.Contains(IdentityRule, "sts:GetAccessKeyInfo") {
		t.Errorf("IdentityRule = %q", IdentityRule)
	}
	for _, a := range []string{"", "iam", "GetRole", "sts"} {
		if IdentityActionAllowed(a) {
			t.Errorf("IdentityActionAllowed(%q) = true; a string that is not an action fails closed", a)
		}
	}
}
