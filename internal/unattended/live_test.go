//go:build awslive

package unattended

// Running apps without a sign-in, against real AWS. Never part of the normal
// suite: it runs only with the build tag awslive, when a person decides to, and
// it has not run yet. It reads, simulates and opens sessions. It changes nothing
// in AWS. It prints no credential and no account id.
//
//	go test -tags awslive -count=1 -v -run 'TestLiveSessions|TestLiveWriteRoleDenies' ./internal/unattended/
//
// Use a throwaway account. Before it runs, the person sets up there:
//
//  1. A CuliBox connection with an app turned on, set up without a sign-in, its
//     file applied, and Turn on pressed. The test reads that setup and its key
//     from CuliBox's data folder.
//  2. An AWS profile of their own that may call sts:GetCallerIdentity, the Get
//     and List calls of iam and rolesanywhere, and iam:SimulatePrincipalPolicy.
//
// It reads these from the environment, and skips without the first five:
//
//	CULIBOX_LIVE_ACCOUNT     the account id
//	CULIBOX_LIVE_REGION      the connection's region
//	CULIBOX_LIVE_CONNECTION  the connection's name in CuliBox
//	CULIBOX_LIVE_DATA        CuliBox's data folder
//	CULIBOX_LIVE_PROFILE     the AWS profile of 2
//
// Each of these is for one or two checks, which skip without it. "The app under
// test" is CULIBOX_LIVE_APP, else the first app of the setup that reads Cost
// Explorer, else the first one. The throwaway roles have the trust policy of
// that app's role (the same trust anchor, the same certificate name) and no
// permissions.
//
//	CULIBOX_LIVE_WRITE_ROLE      ARN of the connection's write role, with the file's policy on it
//	CULIBOX_LIVE_SECOND_ANCHOR   ARN of a second, enabled trust anchor holding the SAME certificate as the file's
//	CULIBOX_LIVE_UNLISTED_ROLE   ARN of a throwaway role that CuliBox's profile does not list
//	CULIBOX_LIVE_SECOND_PROFILE  ARN of a throwaway profile that lists that role and the next one
//	CULIBOX_LIVE_PATH_ROLE       ARN of a throwaway role with a path, such as /culibox-live/
//	CULIBOX_LIVE_ONLY_FROM       "outside": the file is applied with only_from set to an address that is
//	                             not this computer's, for example 192.0.2.1/32, and Turn on pressed again
//
// The second anchor must hold the same certificate. With another one AWS refuses
// the certificate itself, and the check would prove nothing about the role.
//
// One check is left to the person, because it would change AWS. IAM does not
// tell names apart by letter case, but a policy's ARN patterns are matched by
// case, and AWS does not say which spelling is checked when a caller sends
// another one. Make a throwaway role named agentbox-live-case and a policy of
// that name, open a write window, and from the session try
// iam:UpdateAssumeRolePolicy, iam:CreatePolicyVersion and iam:DetachRolePolicy
// with the name written as AGENTBOX-LIVE-CASE. Every one must be refused.
//
// Delete the throwaway roles, profile and anchor afterwards.

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

var (
	liveAccountRE = regexp.MustCompile(`[0-9]{12}`)
	liveKeyRE     = regexp.MustCompile(`A[SK]IA[A-Z0-9]{16}`)
	liveLongRE    = regexp.MustCompile(`[A-Za-z0-9+/=]{40,}`)
	liveMailRE    = regexp.MustCompile(`[^\s/:]+@[^\s/:]+`)
)

// liveSafe is a text of AWS or of CuliBox without account ids, keys, tokens and
// sign-in names, which AWS puts into its error messages.
func liveSafe(v any) string {
	s := fmt.Sprint(v)
	for _, re := range []*regexp.Regexp{liveLongRE, liveKeyRE, liveAccountRE, liveMailRE} {
		s = re.ReplaceAllString(s, "<hidden>")
	}
	return s
}

type liveSetup struct {
	ctx     context.Context
	st      State
	ca      *CA
	role    AppRole // of the app under test
	roleARN string
	cfg     aws.Config // the person's own sign-in, for reading and simulating
	reader  AccountReader
}

func liveLoad(t *testing.T) liveSetup {
	t.Helper()
	env := map[string]string{}
	for _, name := range []string{"CULIBOX_LIVE_ACCOUNT", "CULIBOX_LIVE_REGION", "CULIBOX_LIVE_CONNECTION", "CULIBOX_LIVE_DATA", "CULIBOX_LIVE_PROFILE"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Skip("set " + name + " to run this against real AWS (see the top of live_test.go)")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	l := liveSetup{ctx: ctx}

	keys := NewKeys(env["CULIBOX_LIVE_DATA"])
	list, _, err := states{foldersOf(env["CULIBOX_LIVE_DATA"]), keys}.load()
	if err != nil {
		t.Fatal("the setups of that data folder cannot be read: ", liveSafe(err))
	}
	i := slices.IndexFunc(list, func(st State) bool { return st.Connection == env["CULIBOX_LIVE_CONNECTION"] && st.Phase == PhaseOn })
	if i < 0 {
		t.Fatal("that connection does not run its apps without a sign-in there: set it up and press Turn on first")
	}
	l.st = list[i]
	// Before anything reaches AWS: the setup is the one the person named.
	if l.st.Account != env["CULIBOX_LIVE_ACCOUNT"] || l.st.Region != env["CULIBOX_LIVE_REGION"] {
		t.Fatal("that setup is for another account or region than CULIBOX_LIVE_ACCOUNT and CULIBOX_LIVE_REGION say")
	}
	if l.ca, err = keys.Load(l.st.ID); err != nil {
		t.Fatal("the key of that setup cannot be read: ", liveSafe(err))
	}

	app := os.Getenv("CULIBOX_LIVE_APP")
	for _, r := range l.st.Applied {
		switch {
		case app != "" && r.App != app:
		case l.role.App == "", app == "" && slices.Contains(r.Actions, "ce:GetCostAndUsage") && !slices.Contains(l.role.Actions, "ce:GetCostAndUsage"):
			l.role = r
		}
	}
	if l.role.App == "" {
		t.Fatal("the setup has no role for CULIBOX_LIVE_APP")
	}
	l.roleARN = l.st.roleARN(l.role)

	l.cfg, err = awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(l.st.Region), awsconfig.WithSharedConfigProfile(env["CULIBOX_LIVE_PROFILE"]))
	if err != nil {
		t.Fatal("CULIBOX_LIVE_PROFILE cannot be loaded: ", liveSafe(err))
	}
	who, err := sts.NewFromConfig(l.cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal("sign in with CULIBOX_LIVE_PROFILE first: ", liveSafe(err))
	}
	if aws.ToString(who.Account) != l.st.Account {
		t.Fatal("CULIBOX_LIVE_PROFILE is signed in to another account")
	}
	creds, err := l.cfg.Credentials.Retrieve(ctx)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	if l.reader, err = NewAccountReader(ctx, creds, l.st.Region, env["CULIBOX_LIVE_PROFILE"]); err != nil {
		t.Fatal(liveSafe(err))
	}
	return l
}

// open asks for a session with a certificate made for app.
func (l liveSetup) open(t *testing.T, app, anchor, profile, role string) (Session, error) {
	t.Helper()
	now := time.Now()
	leaf, err := l.ca.Leaf(app, now)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	return Client{}.CreateSession(l.ctx, SessionInput{Region: l.st.Region, AnchorARN: anchor, ProfileARN: profile, RoleARN: role, Leaf: leaf}, now)
}

// own is a session of the app under test, the way a step gets one.
func (l liveSetup) own(t *testing.T) Session {
	t.Helper()
	s, err := l.open(t, l.role.App, l.st.AnchorARN, l.st.ProfileARN, l.roleARN)
	if err != nil {
		t.Fatal("no session for the app's own role: ", liveSafe(err))
	}
	return s
}

func liveCreds(s Session) aws.CredentialsProvider {
	return credentials.NewStaticCredentialsProvider(s.AccessKeyID, s.SecretAccessKey.Reveal(), s.SessionToken.Reveal())
}

// liveCost asks Cost Explorer for yesterday, one request (AWS charges $0.01),
// and returns the status and the error's name.
func liveCost(t *testing.T, ctx context.Context, s Session) (int, string) {
	t.Helper()
	day := time.Now().UTC().AddDate(0, 0, -2)
	body := fmt.Sprintf(`{"TimePeriod":{"Start":%q,"End":%q},"Granularity":"DAILY","Metrics":["UnblendedCost"]}`,
		day.Format(time.DateOnly), day.AddDate(0, 0, 1).Format(time.DateOnly))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://ce.us-east-1.amazonaws.com/", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "AWSInsightsIndexService.GetCostAndUsage")
	sum := sha256.Sum256([]byte(body))
	creds := aws.Credentials{AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey.Reveal(), SessionToken: s.SessionToken.Reveal()}
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "ce", "us-east-1", time.Now()); err != nil {
		t.Fatal(liveSafe(err))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	defer resp.Body.Close()
	var said struct {
		Type string `json:"__type"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	_ = json.Unmarshal(b, &said)
	return resp.StatusCode, liveSafe(said.Type)
}

// askFor sends the request of CreateSession asking for seconds, which CuliBox
// itself never varies, and returns the status and when the session would end.
func (l liveSetup) askFor(t *testing.T, seconds int) (status int, ends time.Time) {
	t.Helper()
	now := time.Now().UTC()
	leaf, err := l.ca.Leaf(l.role.App, now)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	req, err := liveRequest(l.ctx, "https://rolesanywhere."+l.st.Region+".amazonaws.com", l.st.Region, l.st.AnchorARN, l.st.ProfileARN, l.roleARN, leaf.cert.Raw, leaf.cert.SerialNumber.String(), leaf.key, seconds, now)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(liveSafe(err))
	}
	defer resp.Body.Close()
	var said struct {
		CredentialSet []struct {
			Credentials struct {
				Expiration time.Time `json:"expiration"`
			} `json:"credentials"`
		} `json:"credentialSet"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	_ = json.Unmarshal(b, &said)
	if len(said.CredentialSet) > 0 {
		ends = said.CredentialSet[0].Credentials.Expiration
	}
	return resp.StatusCode, ends
}

// liveRequest is newSessionRequest with the length of the session as a
// parameter.
func liveRequest(ctx context.Context, base, region, anchor, profile, role string, certDER []byte, serial string, key *ecdsa.PrivateKey, seconds int, now time.Time) (*http.Request, error) {
	body := fmt.Appendf(nil, `{"durationSeconds":%d}`, seconds)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/sessions", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	query := url.Values{"profileArn": {profile}, "roleArn": {role}, "trustAnchorArn": {anchor}}.Encode()
	req.URL.RawQuery = query
	date := now.Format(amzDate)
	cert := base64.StdEncoding.EncodeToString(certDER)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Amz-Date", date)
	req.Header.Set("X-Amz-X509", cert)
	const signed = "content-type;host;x-amz-date;x-amz-x509"
	canonical := strings.Join([]string{http.MethodPost, req.URL.EscapedPath(), query, "content-type:application/json",
		"host:" + req.URL.Host, "x-amz-date:" + date, "x-amz-x509:" + cert, "", signed, hexSHA256(body)}, "\n")
	scope := date[:8] + "/" + region + "/" + signService + "/aws4_request"
	digest := sha256.Sum256([]byte(signAlgorithm + "\n" + date + "\n" + scope + "\n" + hexSHA256([]byte(canonical))))
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		signAlgorithm, serial, scope, signed, hex.EncodeToString(signature)))
	return req, nil
}

// TestLiveSessions is what the certificate opens, and what it does not.
func TestLiveSessions(t *testing.T) {
	l := liveLoad(t)
	outside := os.Getenv("CULIBOX_LIVE_ONLY_FROM") == "outside"
	need := func(t *testing.T, name string) string {
		t.Helper()
		v := os.Getenv(name)
		if v == "" {
			t.Skip("set " + name + " for this check (see the top of live_test.go)")
		}
		return v
	}
	refused := func(t *testing.T, err error, meaning string) {
		t.Helper()
		switch {
		case err == nil:
			t.Fatal(meaning)
		case !errors.Is(err, ErrRefused):
			t.Fatal("no answer either way, try again: ", liveSafe(err))
		}
	}

	t.Run("a_session_opens_the_app_role_and_is_named_by_the_certificate", func(t *testing.T) {
		const meaning = "failure means: AWS does not take the request CuliBox signs, or answers in another shape than CuliBox expects, and no app runs without a sign-in: "
		s, err := l.open(t, l.role.App, l.st.AnchorARN, l.st.ProfileARN, l.roleARN)
		if err != nil {
			t.Fatal(meaning, liveSafe(err))
		}
		cfg := l.cfg.Copy()
		cfg.Credentials = liveCreds(s)
		who, err := sts.NewFromConfig(cfg).GetCallerIdentity(l.ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			t.Fatal(meaning, liveSafe(err))
		}
		want := "arn:" + l.st.Partition + ":sts::" + l.st.Account + ":assumed-role/" + l.role.Name(l.st.ID) + "/" + s.Serial
		if aws.ToString(who.Arn) != want {
			t.Fatal("failure means: the session is not named by the certificate's serial number, so Check refuses it: ", liveSafe(aws.ToString(who.Arn)))
		}
	})

	t.Run("cost_explorer_accepts_the_session", func(t *testing.T) {
		if outside || !slices.Contains(l.role.Actions, "ce:GetCostAndUsage") {
			t.Skip("needs an app that reads Cost Explorer, and only_from not set to another address")
		}
		if status, name := liveCost(t, l.ctx, l.own(t)); status != http.StatusOK {
			t.Fatalf("failure means: a session of an app role cannot read Cost Explorer, so 1cost cannot run without a sign-in: status %d %s", status, name)
		}
	})

	t.Run("a_read_outside_the_list_is_refused", func(t *testing.T) {
		if slices.Contains(l.role.Actions, "iam:ListUsers") {
			t.Skip("the app under test may list users")
		}
		cfg := l.cfg.Copy()
		cfg.Credentials = liveCreds(l.own(t))
		_, err := iam.NewFromConfig(cfg).ListUsers(l.ctx, &iam.ListUsersInput{MaxItems: aws.Int32(1)})
		if code := awsCode(err); code != "AccessDenied" {
			t.Fatalf("failure means: the app's role can read more than the app's list: the answer was %q", code)
		}
	})

	t.Run("another_apps_name_is_refused", func(t *testing.T) {
		_, err := l.open(t, "culibox-live-other", l.st.AnchorARN, l.st.ProfileARN, l.roleARN)
		refused(t, err, "failure means: a certificate made for one app opens another app's role")
	})

	t.Run("a_second_trust_anchor_is_refused", func(t *testing.T) {
		anchor := need(t, "CULIBOX_LIVE_SECOND_ANCHOR")
		a, err := l.reader.TrustAnchor(l.ctx, anchor)
		if err != nil {
			t.Fatal(liveSafe(err))
		}
		if holds, _ := holdsCert(a.Bundle, l.ca.CertPEM()); !holds || !a.Enabled {
			t.Fatal("the second anchor does not hold CuliBox's certificate, or is off: this check would prove nothing")
		}
		_, err = l.open(t, l.role.App, anchor, l.st.ProfileARN, l.roleARN)
		refused(t, err, "failure means: the role does not hold its sessions to CuliBox's own trust anchor")
	})

	t.Run("a_role_the_profile_does_not_list_is_refused", func(t *testing.T) {
		_, err := l.open(t, l.role.App, l.st.AnchorARN, l.st.ProfileARN, need(t, "CULIBOX_LIVE_UNLISTED_ROLE"))
		refused(t, err, "failure means: the profile's list of roles keeps nothing out")
	})

	t.Run("the_same_role_opens_through_a_profile_that_lists_it", func(t *testing.T) {
		role, profile := need(t, "CULIBOX_LIVE_UNLISTED_ROLE"), need(t, "CULIBOX_LIVE_SECOND_PROFILE")
		if _, err := l.open(t, l.role.App, l.st.AnchorARN, profile, role); err != nil {
			t.Fatal("failure means: the refusal of the check before was the role's own trust and not the profile's list, so it proved nothing: ", liveSafe(err))
		}
	})

	t.Run("a_role_with_a_path_comes_back_with_the_same_arn", func(t *testing.T) {
		role, profile := need(t, "CULIBOX_LIVE_PATH_ROLE"), need(t, "CULIBOX_LIVE_SECOND_PROFILE")
		if _, err := l.open(t, l.role.App, l.st.AnchorARN, profile, role); err != nil {
			t.Fatal("failure means: AWS writes a role's ARN in another way than it was asked for, or a role with a path cannot be opened: ", liveSafe(err))
		}
	})

	t.Run("the_profile_holds_a_session_to_15_minutes", func(t *testing.T) {
		if status, _ := l.askFor(t, sessionSeconds); status != http.StatusCreated {
			t.Fatalf("the request of this check is not taken even for 900 seconds (status %d), so it proves nothing", status)
		}
		status, ends := l.askFor(t, 3600)
		switch {
		case status == http.StatusCreated && (ends.IsZero() || time.Until(ends) > maxSessionLife):
			t.Fatalf("failure means: whoever has the key can get sessions longer than 15 minutes; this one would last %s", time.Until(ends).Round(time.Minute))
		case status != http.StatusCreated:
			t.Logf("AWS refused to give an hour (status %d) and did not shorten it", status)
		}
	})

	t.Run("the_trust_anchor_keeps_the_certificate_text", func(t *testing.T) {
		a, err := l.reader.TrustAnchor(l.ctx, l.st.AnchorARN)
		if err != nil {
			t.Fatal(liveSafe(err))
		}
		if a.Bundle != l.ca.CertPEM() {
			t.Fatalf("failure means: AWS keeps the certificate in another text than the file sends, so every terraform plan shows a change (the same once blank space is cut: %v)",
				strings.TrimSpace(a.Bundle) == strings.TrimSpace(l.ca.CertPEM()))
		}
	})

	t.Run("only_from_keeps_the_reads_to_those_addresses", func(t *testing.T) {
		if !outside || !slices.Contains(l.role.Actions, "ce:GetCostAndUsage") {
			t.Skip("needs CULIBOX_LIVE_ONLY_FROM=outside and an app that reads Cost Explorer (see the top of live_test.go)")
		}
		if status, name := liveCost(t, l.ctx, l.own(t)); status == http.StatusOK || !strings.Contains(name, "AccessDenied") {
			t.Fatalf("failure means: only_from does not keep an app's reads to the named addresses: status %d %s", status, name)
		}
	})
}

// TestLiveWriteRoleDenies asks IAM's simulator what the write role may do to the
// trust the apps rest on. Nothing is changed.
func TestLiveWriteRoleDenies(t *testing.T) {
	l := liveLoad(t)
	write := os.Getenv("CULIBOX_LIVE_WRITE_ROLE")
	if write == "" {
		t.Skip("set CULIBOX_LIVE_WRITE_ROLE for this check")
	}
	iamARN := "arn:" + l.st.Partition + ":iam::" + l.st.Account + ":"
	trustPolicy := iamARN + "policy/agentbox-app-trust-" + l.st.ID
	denied := func(t *testing.T, meaning, action, resource, detached string) {
		t.Helper()
		in := &iam.SimulatePrincipalPolicyInput{PolicySourceArn: &write, ActionNames: []string{action}, ResourceArns: []string{resource}}
		if detached != "" {
			in.ContextEntries = []iamtypes.ContextEntry{{ContextKeyName: aws.String("iam:PolicyARN"),
				ContextKeyType: iamtypes.ContextKeyTypeEnumString, ContextKeyValues: []string{detached}}}
		}
		out, err := iam.NewFromConfig(l.cfg).SimulatePrincipalPolicy(l.ctx, in)
		if err != nil {
			t.Fatal("the simulation did not answer: ", liveSafe(err))
		}
		if len(out.EvaluationResults) != 1 || out.EvaluationResults[0].EvalDecision != iamtypes.PolicyEvaluationDecisionTypeExplicitDeny {
			decision := "none"
			if len(out.EvaluationResults) == 1 {
				decision = string(out.EvaluationResults[0].EvalDecision)
			}
			t.Errorf("%s: %s on %s is %s", meaning, action, liveSafe(resource), decision)
		}
	}

	t.Run("the_write_role_is_denied_every_change_to_the_trust", func(t *testing.T) {
		const meaning = "failure means: a write window can change what lets the apps in"
		role := iamARN + "role/" + l.role.Name(l.st.ID)
		for _, c := range []struct{ action, resource, detached string }{
			{"rolesanywhere:UpdateTrustAnchor", l.st.AnchorARN, ""},
			{"rolesanywhere:DisableTrustAnchor", l.st.AnchorARN, ""},
			{"rolesanywhere:CreateTrustAnchor", "*", ""},
			{"rolesanywhere:UpdateProfile", l.st.ProfileARN, ""},
			{"rolesanywhere:CreateProfile", "*", ""},
			{"iam:UpdateAssumeRolePolicy", role, ""},
			{"iam:PutRolePolicy", role, ""},
			{"iam:AttachRolePolicy", role, ""},
			{"iam:CreatePolicyVersion", trustPolicy, ""},
			{"iam:DetachRolePolicy", write, trustPolicy},
		} {
			denied(t, meaning, c.action, c.resource, c.detached)
		}
	})

	t.Run("a_name_in_another_letter_case_is_denied_too", func(t *testing.T) {
		const meaning = "failure means: the denies are matched by letter case, so the check by hand at the top of live_test.go decides whether a window can get round them"
		role := iamARN + "role/" + strings.ToUpper(l.role.Name(l.st.ID))
		policy := iamARN + "policy/" + strings.ToUpper("agentbox-app-trust-"+l.st.ID)
		denied(t, meaning, "iam:UpdateAssumeRolePolicy", role, "")
		denied(t, meaning, "iam:CreatePolicyVersion", policy, "")
		denied(t, meaning, "iam:DetachRolePolicy", role, iamARN+"policy/anything")
		denied(t, meaning, "iam:DetachRolePolicy", write, policy)
	})
}
