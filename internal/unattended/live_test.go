//go:build awslive

package unattended

// Running apps without a sign-in, against real AWS. Never part of the normal
// suite: it runs only with the build tag awslive, when a person decides to, and
// it has not run yet. It reads, simulates and opens sessions. It changes nothing
// in AWS. It prints no credential and no account id.
//
//	go test -tags awslive -count=1 -v -run 'TestLive(RefusalHelpers|Sessions|WriteRoleDenies)' ./internal/unattended/
//
// TestLiveRefusalHelpers needs no environment and reaches nothing: it checks
// how the others tell a refusal from a failed call.
//
// Use a throwaway account. It costs money: every Cost Explorer request is $0.01,
// and a run makes up to two.
//
// For the check of letter case by hand, below, set elevate.allow_iam on the
// connection and apply the current docs/aws/agent-role module before step 1 of
// the setup: set later, it counts as a change of the setup. Or do that check
// through another connection of the account, whose write role needs the module
// too.
//
// Before it runs, the person sets up there:
//
//  1. A CuliBox connection with an app turned on (1cost, for the Cost Explorer
//     checks), set up without a sign-in, its file applied, and Turn on pressed.
//     The test reads that setup and its key from CuliBox's data folder.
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
//
// The second anchor must hold the same certificate. With another one AWS refuses
// the certificate itself, and the check would prove nothing about the role.
//
// The second anchor and the second profile are what CuliBox warns about: the
// next Turn on asks to accept the throwaway roles, and the weekly check can stop
// the setup, after which this test ends with "press Turn on first". Run it soon
// after making them. When that happens, press Check, accept the roles, press
// Turn on, and run it again.
//
// only_from has a run of its own. In the folder of the applied file, write
// only_from = ["192.0.2.1/32"] to terraform.tfvars (an address that is not this
// computer's), run terraform apply, press Check and Turn on, then run with
// CULIBOX_LIVE_ONLY_FROM=outside. Put it back afterwards: remove that line,
// apply, Check and Turn on.
//
// The check of letter case is done by hand, because it changes AWS. IAM does not
// tell names apart by letter case, but a policy's ARN patterns are matched by
// case, and AWS does not say which spelling is checked when a caller sends
// another one. It needs a connection with elevate.allow_iam: without it the
// window itself refuses every change to IAM, whatever the spelling, and the
// check would say nothing.
//
//  1. With your own sign-in, make a role and a policy named agentbox-live-case
//     and a role and a policy named culibox-live-free, and attach each policy to
//     the role of its name.
//  2. Open a write window and, from the session, call for culibox-live-free:
//     aws iam update-assume-role-policy, aws iam create-policy-version and
//     aws iam detach-role-policy. All three must succeed. If one does not, stop:
//     the check says nothing in this account. Attach that policy again.
//  3. Make the same three calls with the name written as AGENTBOX-LIVE-CASE: the
//     role name in the first and third, the policy's ARN in the second. Only
//     AccessDenied counts as refused, and every one must be. Any other answer,
//     NoSuchEntity too, is not a refusal: write it down, and if a call
//     succeeded, a window can change what is named agentbox-*.
//
// Afterwards: delete the roles and policies of the letter case check, the
// throwaway roles, the second profile and the second anchor, press Turn off on
// the connection, and run terraform destroy in the folder of the file.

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
	"net"
	"net/http"
	"net/http/httptest"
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
	"github.com/aws/smithy-go"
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

// liveCost asks Cost Explorer for the day before yesterday, one request (AWS
// charges $0.01), and returns the status, the error's name and its message.
func liveCost(t *testing.T, ctx context.Context, s Session) (status int, kind, message string) {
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
		Type    string `json:"__type"`
		Message string `json:"Message"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	_ = json.Unmarshal(b, &said) // the names are matched whatever their case
	return resp.StatusCode, liveSafe(said.Type), liveSafe(said.Message)
}

// The four helpers below say when an answer is a refusal. Anything else, a
// failed call above all, is not one.

// liveNotLetIn: IAM Roles Anywhere said that it does not let this certificate in.
// The text is the error's name and then AWS's message.
func liveNotLetIn(err error) bool {
	if !errors.Is(err, ErrRefused) {
		return false
	}
	why := strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ")
	return why == "AccessDeniedException" || strings.HasPrefix(why, "AccessDeniedException: ")
}

// liveNoLonger: IAM Roles Anywhere refused to give a session as long as asked.
func liveNoLonger(status int, kind string) bool {
	kind, _, _ = strings.Cut(kind, ":")
	return status == http.StatusForbidden && kind == "AccessDeniedException" ||
		status == http.StatusBadRequest && kind == "ValidationException"
}

// liveAccessDenied: IAM said that no policy of the role allows the call. A deny
// by name is another thing, and says nothing about the role's own list.
func liveAccessDenied(err error) bool {
	return awsCode(err) == "AccessDenied" && !strings.Contains(err.Error(), "explicit deny")
}

// liveCostNotAllowed: Cost Explorer said that the role may not ask it. It answers
// AccessDeniedException also when the account has it switched off, which the
// message tells apart.
func liveCostNotAllowed(status int, kind, message string) bool {
	return (status == http.StatusBadRequest || status == http.StatusForbidden) && strings.HasSuffix(kind, "AccessDeniedException") &&
		strings.Contains(message, "is not authorized to perform: ce:GetCostAndUsage") && !strings.Contains(message, "explicit deny")
}

// askFor sends the request of CreateSession asking for seconds, which CuliBox
// itself never varies, and returns the status, the error's name and when the
// session would end.
func (l liveSetup) askFor(t *testing.T, seconds int) (status int, kind string, ends time.Time) {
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
	return resp.StatusCode, liveSafe(resp.Header.Get("X-Amzn-ErrorType")), ends
}

// onlyFrom are the addresses that the applied role of the app under test is held
// to, none without only_from.
func (l liveSetup) onlyFrom(t *testing.T) []string {
	t.Helper()
	policies, err := l.reader.RolePolicies(l.ctx, l.role.Name(l.st.ID))
	if err != nil || len(policies) != 1 {
		t.Fatalf("the policy of the app's role cannot be read (%d found): %s", len(policies), liveSafe(err))
	}
	from, same := readsAre(policies[0].Doc, l.role.Actions)
	if !same {
		t.Fatal("the app's role in AWS has another list of reads than the setup: press Check")
	}
	return from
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
		case !liveNotLetIn(err):
			t.Fatal("this is not AWS refusing the certificate, so the check says nothing: ", liveSafe(err))
		}
		t.Log("AWS refused it: ", liveSafe(err))
	}
	costs := slices.Contains(l.role.Actions, "ce:GetCostAndUsage")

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
		if outside || !costs {
			t.Skip("needs an app that reads Cost Explorer, and only_from not set to another address")
		}
		if status, kind, message := liveCost(t, l.ctx, l.own(t)); status != http.StatusOK {
			t.Fatalf("failure means: a session of an app role cannot read Cost Explorer, so 1cost cannot run without a sign-in: status %d %s %s", status, kind, message)
		}
	})

	t.Run("a_read_outside_the_list_is_refused", func(t *testing.T) {
		if outside || slices.Contains(l.role.Actions, "iam:ListUsers") {
			t.Skip("needs an app that may not list users, and only_from not set to another address: else the refusal says nothing about the list")
		}
		users := &iam.ListUsersInput{MaxItems: aws.Int32(1)}
		if _, err := iam.NewFromConfig(l.cfg).ListUsers(l.ctx, users); err != nil {
			t.Fatal("CULIBOX_LIVE_PROFILE cannot list users either, so the check would prove nothing: ", liveSafe(err))
		}
		s := l.own(t)
		// With only_from set, a wrong address refuses every read. So a read of the
		// list has to work first.
		if len(l.onlyFrom(t)) > 0 {
			if !costs {
				t.Skip("only_from is set and the app has no read to try first")
			}
			if status, kind, _ := liveCost(t, l.ctx, s); status != http.StatusOK {
				t.Fatalf("a read of the app's list does not work from here (status %d %s), so a refusal would say nothing", status, kind)
			}
		}
		cfg := l.cfg.Copy()
		cfg.Credentials = liveCreds(s)
		if _, err := iam.NewFromConfig(cfg).ListUsers(l.ctx, users); !liveAccessDenied(err) {
			t.Fatalf("failure means: the app's role can read more than the app's list, or the call did not reach a decision: %s", liveSafe(err))
		}
	})

	t.Run("another_apps_name_is_refused", func(t *testing.T) {
		l.own(t) // the same role opens with its own name
		_, err := l.open(t, "culibox-live-other", l.st.AnchorARN, l.st.ProfileARN, l.roleARN)
		refused(t, err, "failure means: a certificate made for one app opens another app's role")
	})

	t.Run("a_second_trust_anchor_is_refused", func(t *testing.T) {
		anchor := need(t, "CULIBOX_LIVE_SECOND_ANCHOR")
		if anchor == l.st.AnchorARN {
			t.Fatal("CULIBOX_LIVE_SECOND_ANCHOR is CuliBox's own trust anchor")
		}
		a, err := l.reader.TrustAnchor(l.ctx, anchor)
		if err != nil {
			t.Fatal(liveSafe(err))
		}
		if holds, _ := holdsCert(a.Bundle, l.ca.CertPEM()); !holds || !a.Enabled {
			t.Fatal("the second anchor does not hold CuliBox's certificate, or is off: this check would prove nothing")
		}
		l.own(t) // the same role opens through CuliBox's own anchor
		_, err = l.open(t, l.role.App, anchor, l.st.ProfileARN, l.roleARN)
		refused(t, err, "failure means: the role does not hold its sessions to CuliBox's own trust anchor")
	})

	t.Run("a_role_the_profile_does_not_list_is_refused", func(t *testing.T) {
		role, profile := need(t, "CULIBOX_LIVE_UNLISTED_ROLE"), need(t, "CULIBOX_LIVE_SECOND_PROFILE")
		// First that the role opens at all, through a profile that lists it: a
		// mistyped role, or one that does not trust us, is refused everywhere.
		if _, err := l.open(t, l.role.App, l.st.AnchorARN, profile, role); err != nil {
			t.Fatal("the role does not open through the second profile either, so a refusal by CuliBox's profile would prove nothing: ", liveSafe(err))
		}
		_, err := l.open(t, l.role.App, l.st.AnchorARN, l.st.ProfileARN, role)
		refused(t, err, "failure means: the profile's list of roles keeps nothing out")
	})

	t.Run("a_role_with_a_path_comes_back_with_the_same_arn", func(t *testing.T) {
		role, profile := need(t, "CULIBOX_LIVE_PATH_ROLE"), need(t, "CULIBOX_LIVE_SECOND_PROFILE")
		if _, name, _ := strings.Cut(role, ":role/"); !strings.Contains(name, "/") {
			t.Fatal("CULIBOX_LIVE_PATH_ROLE names a role without a path")
		}
		if _, err := l.open(t, l.role.App, l.st.AnchorARN, profile, role); err != nil {
			t.Fatal("failure means: AWS writes a role's ARN in another way than it was asked for, or a role with a path cannot be opened: ", liveSafe(err))
		}
	})

	t.Run("the_profile_holds_a_session_to_15_minutes", func(t *testing.T) {
		short := func(ends time.Time) bool { return ends.After(time.Now()) && time.Until(ends) <= maxSessionLife }
		if status, kind, ends := l.askFor(t, sessionSeconds); status != http.StatusCreated || !short(ends) {
			t.Fatalf("the request of this check does not get 15 minutes even when it asks for them (status %d %s, ends %s), so it proves nothing", status, kind, ends)
		}
		status, kind, ends := l.askFor(t, 3600)
		switch {
		case status == http.StatusCreated && !short(ends):
			t.Fatalf("failure means: whoever has the key can get sessions longer than 15 minutes; this one would last %s", time.Until(ends).Round(time.Minute))
		case status == http.StatusCreated:
		case liveNoLonger(status, kind):
			t.Logf("AWS refused to give an hour (status %d %s) and did not shorten it", status, kind)
		default:
			t.Fatalf("no answer either way, try again: status %d %s", status, kind)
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
		if !outside || !costs {
			t.Skip("needs CULIBOX_LIVE_ONLY_FROM=outside and an app that reads Cost Explorer (see the top of live_test.go)")
		}
		if len(l.onlyFrom(t)) == 0 {
			t.Fatal("the applied role has no only_from, so a refusal would be something else: apply it first")
		}
		if status, kind, message := liveCost(t, l.ctx, l.own(t)); !liveCostNotAllowed(status, kind, message) {
			t.Fatalf("failure means: only_from does not keep an app's reads to the named addresses, or Cost Explorer gave another answer: status %d %s %s", status, kind, message)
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
	if !strings.HasPrefix(write, iamARN+"role/") {
		t.Fatal("CULIBOX_LIVE_WRITE_ROLE is not a role of the account under test")
	}
	trustPolicy := iamARN + "policy/agentbox-app-trust-" + l.st.ID
	// A role and a policy that nothing here protects.
	free, freePolicy := iamARN+"role/culibox-live-free", iamARN+"policy/culibox-live-free"
	decide := func(t *testing.T, action, resource, detached string) iamtypes.PolicyEvaluationDecisionType {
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
		if len(out.EvaluationResults) != 1 {
			t.Fatalf("the simulation gave %d results for one call", len(out.EvaluationResults))
		}
		return out.EvaluationResults[0].EvalDecision
	}

	t.Run("the_write_role_is_denied_every_change_to_the_trust", func(t *testing.T) {
		const meaning = "failure means: a write window can change what lets the apps in"
		// A role that is denied these on every name, or everything, would pass
		// whatever the file's policy says.
		for _, c := range []struct{ action, resource, detached string }{
			{"rolesanywhere:ListTrustAnchors", "*", ""},
			{"iam:UpdateAssumeRolePolicy", free, ""},
			{"iam:CreatePolicyVersion", freePolicy, ""},
			{"iam:DetachRolePolicy", free, freePolicy},
		} {
			if decide(t, c.action, c.resource, c.detached) == iamtypes.PolicyEvaluationDecisionTypeExplicitDeny {
				t.Fatalf("this role is denied %s on what nothing protects, so the denies below would prove nothing", c.action)
			}
		}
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
			// Taking the trust policy off any role, on a role whose name protects
			// nothing: only the statement about that policy can deny it.
			{"iam:DetachRolePolicy", free, trustPolicy},
		} {
			if d := decide(t, c.action, c.resource, c.detached); d != iamtypes.PolicyEvaluationDecisionTypeExplicitDeny {
				t.Errorf("%s: %s on %s is %s", meaning, c.action, liveSafe(c.resource), d)
			}
		}
	})

	// The simulator judges the text it is given. It cannot say which spelling AWS
	// authorises on a real call, so this only reports.
	t.Run("the_simulator_on_a_name_in_another_letter_case", func(t *testing.T) {
		role := iamARN + "role/" + strings.ToUpper(l.role.Name(l.st.ID))
		policy := iamARN + "policy/" + strings.ToUpper("agentbox-app-trust-"+l.st.ID)
		t.Log("iam:UpdateAssumeRolePolicy: ", decide(t, "iam:UpdateAssumeRolePolicy", role, ""))
		t.Log("iam:CreatePolicyVersion: ", decide(t, "iam:CreatePolicyVersion", policy, ""))
		t.Log("iam:DetachRolePolicy: ", decide(t, "iam:DetachRolePolicy", role, freePolicy))
		t.Skip("not a check: the answer that counts is the check of letter case by hand, at the top of live_test.go")
	})
}

// TestLiveRefusalHelpers needs no environment and reaches no AWS: an answer that
// is not a refusal must never count as one.
func TestLiveRefusalHelpers(t *testing.T) {
	now := time.Now()
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf("demo", now)
	if err != nil {
		t.Fatal(err)
	}
	in := SessionInput{Region: "eu-west-1", AnchorARN: testAnchor, ProfileARN: testProfile, RoleARN: demoRole, Leaf: leaf}
	for _, c := range []struct {
		name   string
		status int // 0: nothing listens
		kind   string
		want   bool
	}{
		{"access denied", 403, "AccessDeniedException", true},
		{"no reason named", 403, "", false},
		{"bad request", 400, "ValidationException", false},
		{"not found", 404, "ResourceNotFoundException", false},
		{"too many requests", 429, "ThrottlingException", false},
		{"server error", 500, "InternalServerException", false},
		{"network error", 0, "", false},
	} {
		t.Run("session/"+c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Amzn-ErrorType", c.kind)
				w.WriteHeader(c.status)
				io.WriteString(w, `{"message":"AccessDeniedException is named here too"}`)
			}))
			defer srv.Close()
			if c.status == 0 {
				srv.Close()
			}
			_, err := Client{Endpoint: srv.URL}.CreateSession(context.Background(), in, time.Now())
			if err == nil || liveNotLetIn(err) != c.want {
				t.Fatalf("a refusal = %v, want %v: %v", liveNotLetIn(err), c.want, err)
			}
			if got := liveNoLonger(c.status, c.kind); got != (c.name == "access denied" || c.name == "bad request") {
				t.Fatalf("a refusal of the length = %v", got)
			}
		})
	}
	if liveNoLonger(201, "") {
		t.Error("a session that was given is no refusal")
	}

	sdk := func(code, message string) error { return &smithy.GenericAPIError{Code: code, Message: message} }
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"access denied":     {sdk("AccessDenied", "no identity-based policy allows the iam:ListUsers action"), true},
		"denied by name":    {sdk("AccessDenied", "with an explicit deny in a service control policy"), false},
		"bad request":       {sdk("ValidationError", ""), false},
		"not found":         {sdk("NoSuchEntity", ""), false},
		"too many requests": {sdk("Throttling", ""), false},
		"server error":      {sdk("ServiceFailure", ""), false},
		"expired sign-in":   {sdk("ExpiredToken", ""), false},
		"network error":     {&net.OpError{Op: "dial", Err: errors.New("AccessDenied")}, false},
		"no error":          {nil, false},
	} {
		if liveAccessDenied(c.err) != c.want {
			t.Errorf("IAM, %s: a refusal = %v, want %v", name, !c.want, c.want)
		}
	}

	const notAllowed = "User: x is not authorized to perform: ce:GetCostAndUsage on resource: y because no identity-based policy allows the ce:GetCostAndUsage action"
	for name, c := range map[string]struct {
		status        int
		kind, message string
		want          bool
	}{
		"access denied":         {400, "AccessDeniedException", notAllowed, true},
		"access denied, 403":    {403, "AccessDeniedException", notAllowed, true},
		"Cost Explorer is off":  {400, "AccessDeniedException", "User not enabled for cost explorer access", false},
		"denied by name":        {400, "AccessDeniedException", notAllowed + " with an explicit deny", false},
		"bad request":           {400, "ValidationException", notAllowed, false},
		"not found":             {404, "ResourceNotFoundException", "", false},
		"too many requests":     {429, "ThrottlingException", "", false},
		"server error":          {500, "InternalFailure", notAllowed, false},
		"an answer with a list": {200, "", "", false},
	} {
		if liveCostNotAllowed(c.status, c.kind, c.message) != c.want {
			t.Errorf("Cost Explorer, %s: a refusal = %v, want %v", name, !c.want, c.want)
		}
	}
}
