package awsscope

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// allowListWhat names the allow-list policy for marshalPolicy, which gives it
// its own size error (allowSizeError) instead of the investigate wording.
const allowListWhat = "allow-list session policy"

// allowActionRe is one exact IAM action, "service:Action": no wildcard, no
// space, no policy variable. It is the same shape the app manifest accepts
// for a declared action (internal/apps/manifest actionRE), so what a manifest
// lets through is never refused here for its spelling.
var allowActionRe = regexp.MustCompile(`^[a-z0-9-]+:[A-Za-z0-9]+$`)

// ValidAllowAction accepts one exact action for an allow-list: "service:Action"
// with no "*", "?", space or any other character. "*" and "service:*" are
// refused with the rest: an app that declares no exact action gets no policy.
func ValidAllowAction(a string) error {
	if !allowActionRe.MatchString(a) {
		return fmt.Errorf("allow-list action %q must be one exact action like ce:GetCostAndUsage (no * or ?, no spaces)", a)
	}
	return nil
}

// IdentityRule says, in plain words, what an app step may have in identity
// services. The app manifest check and the broker word their refusal with it.
// It promises less of sts than IdentityActionAllowed lets through:
// sts:GetAccessKeyInfo passes there, and awsprobe.AppRead refuses it.
const IdentityRule = "in identity services (IAM, IAM Identity Center, Identity Store, Organizations, Roles Anywhere, Cognito) an app step may only read (Get, List and Describe actions, none that hands out a credential, token or secret), and in sts only sts:GetCallerIdentity: anything else starts an AWS session that does not keep the step's action limits, or leaves a credential or a permission the step's session policy and lifetime do not bound"

// identityServices are the IAM action prefixes of the services that hold
// identities, credentials and permissions (sso-oauth is IAM Identity Center
// OIDC: CreateToken*, RegisterClient and StartDeviceAuthorization hand out
// tokens or client secrets, and it has no Get action that does). A step reads them only: a write
// (a key, a password, a trust, a boundary removed, an account assignment)
// outlives the step and is not bounded by its session policy.
var identityServices = map[string]bool{
	"iam": true, "sso": true, "sso-directory": true, "sso-oauth": true, "identitystore": true, "organizations": true,
	"rolesanywhere": true, "cognito-idp": true, "cognito-identity": true, "cognito-sync": true,
}

// stsAllowed is all of sts a step may declare (lowercase). It is exact, not
// Get*: sts:GetFederationToken, GetSessionToken, GetWebIdentityToken and
// GetServiceBearerToken all hand out a token or a session of their own.
var stsAllowed = map[string]bool{"sts:getcalleridentity": true, "sts:getaccesskeyinfo": true}

// identitySecretReads are the actions in identityServices that the
// Get/List/Describe prefix admits but that hand out a credential, a token or
// a secret rather than read (lowercase), refused by name:
//   - cognito-identity:GetCredentialsForIdentity: AWS credentials of an
//     identity pool's role;
//   - cognito-identity:GetOpenIdToken: an OpenID token for an identity, which
//     AssumeRoleWithWebIdentity turns into a role's credentials;
//   - cognito-identity:GetOpenIdTokenForDeveloperIdentity: the same for any
//     identity the caller names (IAM-signed, the developer back end's call);
//   - cognito-idp:GetTokensFromRefreshToken: new user pool tokens;
//   - sso:GetRoleCredentials: the IAM Identity Center portal's credentials of
//     an account role;
//   - cognito-idp:DescribeUserPoolClient: the app client's ClientSecret;
//   - cognito-idp:DescribeIdentityProvider and GetIdentityProviderByIdentifier:
//     the provider's details, with an OIDC or social provider's client_secret;
//   - cognito-idp:ListUserPoolClientSecrets: an app client's secrets.
var identitySecretReads = map[string]bool{
	"cognito-identity:getcredentialsforidentity":          true,
	"cognito-identity:getopenidtoken":                     true,
	"cognito-identity:getopenidtokenfordeveloperidentity": true,
	"cognito-idp:gettokensfromrefreshtoken":               true,
	"sso:getrolecredentials":                              true,
	"cognito-idp:describeuserpoolclient":                  true,
	"cognito-idp:describeidentityprovider":                true,
	"cognito-idp:getidentityproviderbyidentifier":         true,
	"cognito-idp:listuserpoolclientsecrets":               true,
}

// IdentityActionAllowed is the identity class rule for an app step's declared
// action (I2): in identityServices only an action whose name starts with Get,
// List or Describe and that hands out no credential, token or secret
// (identitySecretReads), in sts exactly GetCallerIdentity and GetAccessKeyInfo, any
// other service as before (the allow-list and the Deny blocks bound it). It
// matches in any case, as IAM does. A string that is not "service:Action" is
// refused. The app manifest check and broker.AddStep both call it, so a grant
// that never went through the manifest check is refused too.
func IdentityActionAllowed(action string) bool {
	a := strings.ToLower(action)
	svc, name, ok := strings.Cut(a, ":")
	if !ok || svc == "" || name == "" {
		return false
	}
	if svc == "sts" {
		return stsAllowed[a]
	}
	if !identityServices[svc] {
		return true
	}
	if identitySecretReads[a] {
		return false
	}
	return strings.HasPrefix(name, "get") || strings.HasPrefix(name, "list") || strings.HasPrefix(name, "describe")
}

// allowSizeError is an allow-list policy over STS's limit. AllowListPolicy
// fills actions so the text names what the app declared.
type allowSizeError struct {
	n       int
	actions []string
}

func (e *allowSizeError) Error() string {
	shown := e.actions
	more := ""
	if len(shown) > 8 {
		more = fmt.Sprintf(" and %d more", len(shown)-8)
		shown = shown[:8]
	}
	return fmt.Sprintf("the allow-list session policy for %d action(s) (%s%s) is %d characters; STS allows %d. It carries the project's own denies besides the actions, so declare fewer or shorter actions, or use fewer or shorter s3_read entries",
		len(e.actions), strings.Join(shown, ", "), more, e.n, MaxPolicyChars)
}

// AllowListPolicy is the session policy of an app code step: one Allow of
// exactly the declared actions on Resource "*", then the same Deny blocks the
// investigate scope's SessionPolicy emits (S3 objects outside s3Read, secret,
// parameter and DynamoDB item reads, KMS decryption other than through S3). An
// app never exceeds its project's fences: a declared action cannot reach what
// the project forbids (R1).
//
// Actions are checked one by one (ValidAllowAction), sorted and de-duplicated,
// so the same set always gives the same text. An empty list is refused. A
// policy over MaxPolicyChars is refused with a text that names the actions.
// The input slices are not changed.
func AllowListPolicy(partition string, actions, s3Read []string) (string, error) {
	if len(actions) == 0 {
		return "", errors.New("allow-list session policy: the app declares no action")
	}
	acts := slices.Clone(actions)
	for _, a := range acts {
		if err := ValidAllowAction(a); err != nil {
			return "", err
		}
	}
	slices.Sort(acts)
	acts = slices.Compact(acts)
	inv, err := investigateStatements(partition, s3Read)
	if err != nil {
		return "", err
	}
	// inv[0] is the investigate scope's Allow "*"; the Deny blocks follow.
	st := append([]statement{{Effect: "Allow", Action: acts, Resource: "*"}}, inv[1:]...)
	p, err := marshalPolicy(st, allowListWhat)
	var se *allowSizeError
	if errors.As(err, &se) {
		se.actions = acts
	}
	return p, err
}
