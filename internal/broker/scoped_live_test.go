//go:build awslive

package broker

// Limiting an SSO sign-in with sts:GetScopedCredentials, against real AWS. Never
// part of the normal suite: it runs only with the build tag awslive, when a
// person decides to, and it has not run yet. It makes read calls and session
// calls and changes nothing. It prints no credential, no session token and no
// account id.
//
//	go test -tags awslive -count=1 -v -run TestLiveScopedCredentials ./internal/broker/
//
// Before it runs, the person signs in with AWS SSO to a throwaway account, with
// a permission set that allows sts:GetScopedCredentials, iam:ListRoles and
// iam:ListUsers. It reads these from the environment, and skips without the
// first three:
//
//	CULIBOX_LIVE_ACCOUNT      the account id
//	CULIBOX_LIVE_REGION       the connection's region
//	CULIBOX_LIVE_SSO_PROFILE  the connection's source_profile
//
// Each of these is for one check, which skips without it:
//
//	CULIBOX_LIVE_ASSUME_ROLE       ARN of a throwaway role that the permission set may assume
//	CULIBOX_LIVE_S3_OBJECT         bucket/key of a throwaway object in the region that the set may read
//	CULIBOX_LIVE_SSO_PROFILE_BARE  a profile of a permission set without sts:GetScopedCredentials
//
// One thing needs waiting: run it again when the SSO sign-in has less than an
// hour left, and read what fresh_role_credentials_near_the_end_of_a_sign_in
// logs.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/culiops/culibox/internal/awsscope"
)

var liveHiddenRE = []*regexp.Regexp{
	regexp.MustCompile(`[A-Za-z0-9+/=]{40,}`),
	regexp.MustCompile(`A[SK]IA[A-Z0-9]{16}`),
	regexp.MustCompile(`[0-9]{12}`),
	regexp.MustCompile(`[^\s/:]+@[^\s/:]+`),
}

// liveSafe is a text of AWS or of CuliBox without account ids, keys, tokens and
// sign-in names, which AWS puts into its error messages.
func liveSafe(v any) string {
	s := fmt.Sprint(v)
	for _, re := range liveHiddenRE {
		s = re.ReplaceAllString(s, "<hidden>")
	}
	return s
}

// liveCode is the short name of an error, "none" for none.
func liveCode(err error) string {
	var me *MintError
	var api smithy.APIError
	switch {
	case err == nil:
		return "none"
	case errors.As(err, &me):
		return liveSafe(me.Code)
	case errors.As(err, &api):
		return liveSafe(api.ErrorCode())
	}
	return liveSafe(err)
}

// liveSignIn is the credential of the profile, checked to be of the account.
func liveSignIn(t *testing.T, ctx context.Context, profile, account, region string) (Creds, string) {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region), awsconfig.WithSharedConfigProfile(profile))
	if err != nil {
		t.Fatal("the profile cannot be loaded: ", liveSafe(err))
	}
	c, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		t.Fatal("sign in with AWS SSO first: ", liveSafe(err))
	}
	if c.SessionToken == "" || !c.CanExpire {
		t.Fatal("the profile does not give temporary credentials, so it is no SSO sign-in")
	}
	who, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	if aws.ToString(who.Account) != account {
		t.Fatal("the profile is signed in to another account than CULIBOX_LIVE_ACCOUNT says")
	}
	return Creds{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Expiration: c.Expires},
		aws.ToString(who.Arn)
}

func liveConfig(t *testing.T, c Creds, region string) aws.Config {
	t.Helper()
	cfg, err := scopeConfig(c, region)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	return cfg
}

// liveScope calls GetScopedCredentials itself, for what CuliBox never sends. A
// duration of 0 sends none.
func liveScope(t *testing.T, ctx context.Context, c Creds, region, policy string, seconds int32) (Creds, error) {
	t.Helper()
	in := &sts.GetScopedCredentialsInput{Policy: aws.String(policy)}
	if seconds != 0 {
		in.DurationSeconds = aws.Int32(seconds)
	}
	out, err := sts.NewFromConfig(liveConfig(t, c, region)).GetScopedCredentials(ctx, in)
	if err != nil {
		return Creds{}, err
	}
	if out.Credentials == nil {
		return Creds{}, errors.New("AWS answered without credentials")
	}
	k := out.Credentials
	return Creds{AccessKeyID: aws.ToString(k.AccessKeyId), SecretAccessKey: aws.ToString(k.SecretAccessKey),
		SessionToken: aws.ToString(k.SessionToken), Expiration: aws.ToTime(k.Expiration)}, nil
}

// liveObject reads the first byte of bucket/key and returns the status.
func liveObject(t *testing.T, ctx context.Context, c Creds, region, object string) int {
	t.Helper()
	bucket, key, _ := strings.Cut(object, "/")
	u := url.URL{Scheme: "https", Host: "s3." + region + ".amazonaws.com", Path: "/" + bucket + "/" + key}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		t.Fatal("CULIBOX_LIVE_S3_OBJECT must be bucket/key")
	}
	empty := sha256.Sum256(nil)
	hash := hex.EncodeToString(empty[:])
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("X-Amz-Content-Sha256", hash)
	signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
	creds := aws.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken}
	if err := signer.SignHTTP(ctx, creds, req, hash, "s3", region, time.Now()); err != nil {
		t.Fatal(liveSafe(err))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("S3 did not answer")
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestLiveScopedCredentials is what the limit of an app's run is on real AWS.
func TestLiveScopedCredentials(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"CULIBOX_LIVE_ACCOUNT", "CULIBOX_LIVE_REGION", "CULIBOX_LIVE_SSO_PROFILE"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Skip("set " + name + " to run this against real AWS (see the top of scoped_live_test.go)")
		}
	}
	account, region := env["CULIBOX_LIVE_ACCOUNT"], env["CULIBOX_LIVE_REGION"]
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	caller, callerARN := liveSignIn(t, ctx, env["CULIBOX_LIVE_SSO_PROFILE"], account, region)

	// The policy a step of an app would get for this one read.
	policy, err := awsscope.AllowListPolicy("aws", []string{"iam:ListRoles"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	limited := func(t *testing.T) Creds {
		t.Helper()
		got, err := STSScoper{}.Scope(ctx, caller, region, policy, "CuliBox live test")
		if err != nil {
			t.Fatalf("failure means: AWS's answer to the limit is an error CuliBox does not get past: %s", liveCode(err))
		}
		return got
	}
	need := func(t *testing.T, name string) string {
		t.Helper()
		v := os.Getenv(name)
		if v == "" {
			t.Skip("set " + name + " for this check (see the top of scoped_live_test.go)")
		}
		return v
	}
	listUsers := func(t *testing.T, c Creds) error {
		t.Helper()
		_, err := iam.NewFromConfig(liveConfig(t, c, region)).ListUsers(ctx, &iam.ListUsersInput{MaxItems: aws.Int32(1)})
		return err
	}

	t.Run("AWS_answers_and_CuliBox_takes_the_answer", func(t *testing.T) {
		// Scope refuses an answer without the number of policies, without the
		// session's ARN, or one that ends after the caller or past 15 minutes.
		limited(t)
	})

	t.Run("the_session_ARN_has_the_form_CuliBox_compares", func(t *testing.T) {
		got := limited(t).Principal
		role, _, _ := cutLast(got, "/")
		m := gateIdentityRe.FindStringSubmatch(role)
		callerRole, _, _ := cutLast(callerARN, "/")
		if m == nil || m[2] != account || role != callerRole {
			t.Fatal("failure means: CuliBox does not see that the limited credential is the same role, and refuses every one: ", liveSafe(got))
		}
	})

	t.Run("an_allowed_read_works", func(t *testing.T) {
		_, err := iam.NewFromConfig(liveConfig(t, limited(t), region)).ListRoles(ctx, &iam.ListRolesInput{MaxItems: aws.Int32(1)})
		if err != nil {
			t.Fatalf("failure means: a limited credential cannot do what the app declares: %s", liveCode(err))
		}
	})

	t.Run("a_read_outside_the_list_is_refused", func(t *testing.T) {
		if err := listUsers(t, caller); err != nil {
			t.Fatalf("the permission set itself may not list users (%s), so this check would prove nothing", liveCode(err))
		}
		if code := liveCode(listUsers(t, limited(t))); code != "AccessDenied" {
			t.Fatalf("failure means: the limit does not keep a run to the app's reads: the answer was %s", code)
		}
	})

	t.Run("an_S3_object_is_refused", func(t *testing.T) {
		object := need(t, "CULIBOX_LIVE_S3_OBJECT")
		if status := liveObject(t, ctx, caller, region, object); status != http.StatusOK && status != http.StatusPartialContent {
			t.Fatalf("the permission set itself cannot read the object (status %d), so this check would prove nothing", status)
		}
		if status := liveObject(t, ctx, limited(t), region, object); status != http.StatusForbidden {
			t.Fatalf("failure means: a limited credential can read stored data: status %d", status)
		}
	})

	t.Run("assuming_a_role_is_refused", func(t *testing.T) {
		role := need(t, "CULIBOX_LIVE_ASSUME_ROLE")
		assume := func(c Creds) error {
			_, err := sts.NewFromConfig(liveConfig(t, c, region)).AssumeRole(ctx,
				&sts.AssumeRoleInput{RoleArn: &role, RoleSessionName: aws.String("culibox-live")})
			return err
		}
		if err := assume(caller); err != nil {
			t.Fatalf("the permission set itself cannot assume that role (%s), so this check would prove nothing", liveCode(err))
		}
		if code := liveCode(assume(limited(t))); code != "AccessDenied" {
			t.Fatalf("failure means: a limited credential can leave its limit through another role: the answer was %s", code)
		}
	})

	t.Run("without_a_duration_the_result_does_not_outlive_the_caller", func(t *testing.T) {
		got, err := liveScope(t, ctx, caller, region, policy, 0)
		if err != nil {
			t.Logf("AWS refused a call without a duration: %s", liveCode(err))
			return
		}
		if got.Expiration.After(caller.Expiration) {
			t.Fatal("failure means: a limited credential can last longer than the sign-in it was made from")
		}
		t.Logf("without a duration it ends %s before the caller's", caller.Expiration.Sub(got.Expiration).Round(time.Second))
	})

	t.Run("a_longer_duration_than_the_caller_has_left_does_not_outlive_the_caller", func(t *testing.T) {
		seconds := min(int32(time.Until(caller.Expiration)/time.Second)+3600, 129600)
		got, err := liveScope(t, ctx, caller, region, policy, seconds)
		if err != nil {
			t.Logf("AWS refused it: %s", liveCode(err))
			return
		}
		if got.Expiration.After(caller.Expiration) {
			t.Fatal("failure means: a limited credential can last longer than the sign-in it was made from")
		}
	})

	t.Run("too_little_time_left_is_InsufficientSessionLifetime", func(t *testing.T) {
		// A credential with ten minutes left, made here, stands in for a sign-in
		// that ends soon. It may narrow again.
		const again = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["iam:ListRoles","sts:GetScopedCredentials"],"Resource":"*"}]}`
		short, err := liveScope(t, ctx, caller, region, again, 600)
		if err != nil {
			t.Fatalf("no short credential to try with: %s", liveCode(err))
		}
		_, err = STSScoper{}.Scope(ctx, short, region, policy, "CuliBox live test")
		if code := liveCode(err); code != CodeSessionTooShort {
			t.Fatalf("failure means: CuliBox does not tell the person to sign in again when the sign-in ends too soon: the answer was %s", code)
		}
	})

	t.Run("the_longest_list_CuliBox_sends_is_taken_or_is_PackedPolicyTooLarge", func(t *testing.T) {
		var actions []string
		long := policy
		for i := range 200 {
			actions = append(actions, fmt.Sprintf("ec2:DescribeCuliBoxLive%03d", i))
			p, err := awsscope.AllowListPolicy("aws", actions, nil)
			if err != nil {
				break
			}
			long = p
		}
		_, err := STSScoper{}.Scope(ctx, caller, region, long, "CuliBox live test")
		switch code := liveCode(err); code {
		case "none":
			t.Logf("AWS took a policy of %d characters", len(long))
		case CodePackedTooLarge:
		default:
			t.Fatalf("failure means: an app with a long list reads as a moment's trouble, and the press to run it without the limit is not offered: the answer was %s", code)
		}
	})

	t.Run("without_the_permission_the_code_is_AccessDenied", func(t *testing.T) {
		bare, _ := liveSignIn(t, ctx, need(t, "CULIBOX_LIVE_SSO_PROFILE_BARE"), account, region)
		_, err := STSScoper{}.Scope(ctx, bare, region, policy, "CuliBox live test")
		if !errors.Is(err, ErrScopeNotAllowed) {
			t.Fatalf("failure means: CuliBox does not see that the permission set does not allow the limit: the answer was %s", liveCode(err))
		}
	})

	t.Run("fresh_role_credentials_near_the_end_of_a_sign_in", func(t *testing.T) {
		left := time.Until(caller.Expiration)
		if left <= 0 {
			t.Fatal("failure means: AWS hands out role credentials that have already ended")
		}
		t.Logf("the role credentials of this sign-in end in %s", left.Round(time.Minute))
	})
}

func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}
