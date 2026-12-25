package broker

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/culiops/culibox/internal/awsscope"
)

// Scoper narrows a credential: the result keeps the caller's identity, may do
// only what both the caller and policy allow, and ends no later than the caller.
// Its Principal is the ARN AWS gave for it, for the broker to compare.
// note is a short description AWS writes to CloudTrail. An error means there is
// no narrowed credential; the caller's own must not be used in its place.
type Scoper interface {
	Scope(ctx context.Context, c Creds, region, policy, note string) (Creds, error)
}

// SetScoper installs the Scoper; call it before the broker serves.
func (b *Broker) SetScoper(s Scoper) { b.scoper = s }

// ErrScopeNotAllowed: AWS answered the call with AccessDenied. Most often the
// permission set does not allow sts:GetScopedCredentials, but an organisation
// policy that denies it and a session that was revoked get the same answer.
var ErrScopeNotAllowed = errors.New("AWS refused sts:GetScopedCredentials (the permission set, or a policy above it, does not allow it)")

// Codes of a narrowing that failed on this side.
const (
	codeScopeInput  = "ScopeInput"  // nothing was sent: the request could not be a valid one
	codeScopeAnswer = "ScopeAnswer" // AWS answered with something that is not a narrowed credential
)

// Limits of sts:GetScopedCredentials (AWS STS API reference).
const (
	maxScopePolicyChars = 2048
	maxScopePolicyChar  = '\u00FF'
	minScopeNoteChars   = 2
	maxScopeNoteChars   = 256
)

// scopeClockSkew is how far past the time asked for an answer may end, for a
// host clock that is behind AWS's.
const scopeClockSkew = 5 * time.Minute

// STSScoper narrows with sts:GetScopedCredentials, on the region's own STS
// endpoint: the global one does not have the call. It asks for credTTL, and AWS
// refuses that (InsufficientSessionLifetime) when the caller has less time left.
type STSScoper struct{}

func (STSScoper) Scope(ctx context.Context, c Creds, region, policy, note string) (Creds, error) {
	if why := scopeInputRefusal(c, region, policy); why != "" {
		return Creds{}, &MintError{Code: codeScopeInput, Detail: why}
	}
	ctx, cancel := context.WithTimeout(ctx, mintTimeout)
	defer cancel()
	cfg, err := scopeConfig(c, region)
	if err != nil {
		return Creds{}, withCode(classify(err), "ConfigError")
	}
	in := &sts.GetScopedCredentialsInput{Policy: aws.String(policy), DurationSeconds: aws.Int32(int32(credTTL / time.Second))}
	if n := scopeNote(note); n != "" {
		in.ScopedSessionDescription = aws.String(n)
	}
	out, err := sts.NewFromConfig(cfg).GetScopedCredentials(ctx, in)
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) && (api.ErrorCode() == "AccessDenied" || api.ErrorCode() == "AccessDeniedException") {
			return Creds{}, &MintError{Code: api.ErrorCode(), Detail: err.Error(), cause: ErrScopeNotAllowed}
		}
		return Creds{}, classify(err)
	}
	var got Creds
	if k := out.Credentials; k != nil {
		got = Creds{AccessKeyID: aws.ToString(k.AccessKeyId), SecretAccessKey: aws.ToString(k.SecretAccessKey),
			SessionToken: aws.ToString(k.SessionToken), Expiration: aws.ToTime(k.Expiration)}
	}
	if out.SessionInfo != nil {
		got.Principal = aws.ToString(out.SessionInfo.Arn)
	}
	if code, why := scopeAnswerRefusal(got, c, aws.ToInt32(out.ScopedPoliciesCount), time.Now()); why != "" {
		return Creds{}, &MintError{Code: code, Detail: "GetScopedCredentials returned " + why}
	}
	return got, nil
}

// scopeInputRefusal says why the call is not made ("" when it is). An empty
// policy must never reach AWS: with a duration alone the call is valid and
// returns the caller's full permissions.
func scopeInputRefusal(c Creds, region, policy string) string {
	switch n := utf8.RuneCountInString(policy); {
	case strings.TrimSpace(policy) == "":
		return "no policy to narrow the credentials with"
	case n > maxScopePolicyChars:
		return fmt.Sprintf("the policy has %d characters, AWS takes at most %d", n, maxScopePolicyChars)
	case strings.ContainsFunc(policy, func(r rune) bool { return r > maxScopePolicyChar }):
		return "the policy has a character AWS does not take (above U+00FF)"
	}
	if err := awsscope.ValidRegion(region); err != nil {
		return err.Error()
	}
	if c.AccessKeyID == "" || c.SecretAccessKey == "" || c.SessionToken == "" || c.Expiration.IsZero() {
		return "the credentials to narrow are not temporary ones"
	}
	return ""
}

// scopeAnswerRefusal says why got does not show that it was narrowed from caller
// ("" when it does), and the code of it: one of its own when it is a time that
// does not fit this computer's clock. policies is how many scope-down policies
// AWS says apply to it, 0 when AWS did not say.
func scopeAnswerRefusal(got, caller Creds, policies int32, now time.Time) (code, why string) {
	switch {
	case got.AccessKeyID == "" || got.SecretAccessKey == "":
		return codeScopeAnswer, "incomplete credentials"
	case got.SessionToken == "":
		return codeScopeAnswer, "credentials without a session token"
	case got.AccessKeyID == caller.AccessKeyID || got.SecretAccessKey == caller.SecretAccessKey || got.SessionToken == caller.SessionToken:
		return codeScopeAnswer, "the caller's own key or token"
	case policies < 1:
		return codeScopeAnswer, "credentials that no policy narrows"
	case got.Principal == "":
		return codeScopeAnswer, "credentials without saying whose they are"
	case got.Expiration.IsZero():
		return codeScopeAnswer, "credentials without an expiry"
	case !got.Expiration.After(now):
		return CodeScopeClock, "credentials that have already ended"
	case got.Expiration.After(caller.Expiration):
		return codeScopeAnswer, "credentials that end after the ones they were made from"
	case got.Expiration.After(now.Add(credTTL + scopeClockSkew)):
		return CodeScopeClock, "credentials that last longer than asked"
	}
	return "", ""
}

// scopeConfig is an AWS config for one call signed with c. It reads the
// environment (proxy, endpoint, AWS_CA_BUNDLE) but no profile: the credential is
// given, no profile is known here, and the SDK's own loader fails when a daemon
// AWS_PROFILE names one it cannot find.
func scopeConfig(c Creds, region string) (aws.Config, error) {
	env, err := awsconfig.NewEnvConfig()
	if err != nil {
		return aws.Config{}, err
	}
	client := awshttp.NewBuildableClient()
	if env.CustomCABundle != "" {
		pem, err := os.ReadFile(env.CustomCABundle)
		if err != nil {
			return aws.Config{}, fmt.Errorf("read AWS_CA_BUNDLE: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return aws.Config{}, errors.New("AWS_CA_BUNDLE holds no certificate")
		}
		client = client.WithTransportOptions(func(t *http.Transport) { t.TLSClientConfig.RootCAs = roots })
	}
	return aws.Config{Region: region, HTTPClient: client, ConfigSources: []any{env},
		Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)}, nil
}

// scopeNote makes note one AWS accepts, since a description is not worth failing
// the call for: other characters become "?", the end is cut, and one too short
// is left out.
func scopeNote(note string) string {
	r := []rune(strings.Map(func(c rune) rune {
		if c == '\t' || c == '\n' || c == '\r' || (c >= ' ' && c <= '~') || (c >= 0xA1 && c <= 0xFF) {
			return c
		}
		return '?'
	}, note))
	if len(r) < minScopeNoteChars {
		return ""
	}
	return string(r[:min(len(r), maxScopeNoteChars)])
}
