package unattended

import (
	"bytes"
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
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/awsscope"
)

const (
	signAlgorithm = "AWS4-X509-ECDSA-SHA256"
	signService   = "rolesanywhere"
	amzDate       = "20060102T150405Z"

	sessionSeconds = 900
	// The longest a session may last: what was asked for, and a minute for
	// rounding. A longer one means the 15 minutes were not kept.
	maxSessionLife = 16 * time.Minute
	// AWS accepts a request signed up to five minutes away from its own time.
	maxClockSkew = 5 * time.Minute

	maxReply       = 64 << 10
	maxReason      = 200
	requestTimeout = 30 * time.Second
)

var (
	// ErrRefused is AWS saying no: the certificate, the role, the profile or
	// the anchor is not what it accepts. Right after a change in AWS it can
	// also mean that the change has not spread yet, which takes from seconds to
	// minutes; whoever just made one may ask again later. This package does not.
	ErrRefused = errors.New("AWS refused the certificate sign-in")
	// ErrClock is a refusal while this computer's time is too far from AWS's.
	ErrClock = errors.New("this computer's clock is wrong")
)

// SessionInput says which role to open, and with what.
type SessionInput struct {
	Region, AnchorARN, ProfileARN, RoleARN string
	Leaf                                   Leaf
}

// Session is a credential that AWS gave. Printing it or writing it as JSON
// never shows the secret parts.
type Session struct {
	AccessKeyID     string
	SecretAccessKey Secret `json:"-"`
	SessionToken    Secret `json:"-"`
	// ExpiresHere is the end on this computer's clock: compare this one with
	// time.Now. Expires is the same moment on AWS's clock, as AWS gave it: hand
	// that one on with the credential. They differ by how far the clocks are
	// apart, at most five minutes.
	ExpiresHere time.Time
	Expires     time.Time
	RoleARN     string
	Serial      string // the certificate's serial number in hex: the session's name in CloudTrail
}

// Secret is one secret part of a credential. The text is behind a pointer
// because fmt does not always ask a type how to print itself: not for a value
// in an unexported field, and not for a verb that does not fit. What it then
// prints is an address.
type Secret struct{ p *string }

// NewSecret wraps s.
func NewSecret(s string) Secret { return Secret{&s} }

// Reveal returns the text, "" for the zero Secret.
func (s Secret) Reveal() string {
	if s.p == nil {
		return ""
	}
	return *s.p
}

// String says that there is a secret, not which.
func (s Secret) String() string { return "[secret]" }

// Format makes every fmt verb print String.
func (s Secret) Format(f fmt.State, _ rune) { io.WriteString(f, s.String()) }

// String names the session without its credential.
func (s Session) String() string {
	return fmt.Sprintf("session %s of %s, until %s", s.Serial, s.RoleARN, s.Expires.UTC().Format(time.RFC3339))
}

// Format makes every fmt verb print String.
func (s Session) Format(f fmt.State, _ rune) { io.WriteString(f, s.String()) }

// Client calls IAM Roles Anywhere. The zero value reaches AWS itself.
type Client struct {
	HTTP     *http.Client // nil = http.DefaultClient's transport
	Endpoint string       // "" = https://rolesanywhere.<region>.<dns suffix>; plain http only to this computer
}

// CreateSession trades the leaf for a session of 15 minutes, in one request
// that is never repeated and never redirected. It fails unless the answer is a
// whole credential for exactly the role asked for.
func (c Client) CreateSession(ctx context.Context, in SessionInput, now time.Time) (Session, error) {
	suffix, err := in.check()
	if err != nil {
		return Session{}, err
	}
	base := c.Endpoint
	if base == "" {
		base = "https://rolesanywhere." + in.Region + "." + suffix
	}
	if err := checkEndpoint(base); err != nil {
		return Session{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := newSessionRequest(ctx, base, in, now.UTC())
	if err != nil {
		return Session{}, err
	}

	client := http.Client{}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		// url.Error repeats the whole address, account and all.
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err
		}
		return Session{}, fmt.Errorf("reach IAM Roles Anywhere in %s: %w", in.Region, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return Session{}, fmt.Errorf("read the answer of IAM Roles Anywhere: %w", err)
	}

	// AWS judges the request and sets the session's end by its own clock.
	awsNow, dateErr := http.ParseTime(resp.Header.Get("Date"))
	skewKnown := dateErr == nil
	if resp.StatusCode != http.StatusCreated {
		if !refusedStatus(resp.StatusCode) {
			return Session{}, fmt.Errorf("IAM Roles Anywhere answered with HTTP %d", resp.StatusCode)
		}
		why := refusalReason(resp, body)
		if off := now.Sub(awsNow); skewKnown && off.Abs() > maxClockSkew {
			side := "ahead of"
			if off < 0 {
				side = "behind"
			}
			return Session{}, fmt.Errorf("%w: it is %d minutes %s AWS (%s)", ErrClock, int(off.Abs().Round(time.Minute).Minutes()), side, why)
		}
		return Session{}, fmt.Errorf("%w: %s", ErrRefused, why)
	}
	if len(body) > maxReply {
		return Session{}, errors.New("the answer of IAM Roles Anywhere is too long")
	}
	// Measure the session's length on the clock that set its end. A time that
	// AWS would not have accepted the request at is not believed.
	if !skewKnown || now.Sub(awsNow).Abs() > maxClockSkew {
		awsNow = now
	}
	s, err := readSession(body, in, awsNow)
	if err != nil {
		return Session{}, err
	}
	s.ExpiresHere = now.Add(s.Expires.Sub(awsNow)).Round(0) // a time of day: the monotonic clock stops while the computer sleeps
	return s, nil
}

// checkEndpoint keeps the answer, which is a credential, off the network in
// plain text.
func checkEndpoint(base string) error {
	u, err := url.Parse(base)
	if err == nil && u.Hostname() != "" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return errors.New("the address of IAM Roles Anywhere must start with https://")
}

var rolesAnywhereRE = regexp.MustCompile(`^arn:([a-z-]+):rolesanywhere:([a-z0-9-]+):(\d{12}):(trust-anchor|profile)/[0-9a-f-]{36}$`)

// check refuses an input AWS could only refuse, and returns the partition's DNS
// suffix. The region becomes part of a host name, so it must be a real one.
func (in SessionInput) check() (dnsSuffix string, err error) {
	if err := awsscope.ValidRegion(in.Region); err != nil {
		return "", err
	}
	if err := awsscope.ValidRoleARN(in.RoleARN); err != nil {
		return "", err
	}
	partition, account := awsscope.PartitionOf(in.RoleARN), awsscope.AccountOf(in.RoleARN)
	for _, a := range []struct{ arn, kind string }{{in.AnchorARN, "trust-anchor"}, {in.ProfileARN, "profile"}} {
		m := rolesAnywhereRE.FindStringSubmatch(a.arn)
		if m == nil || m[4] != a.kind {
			return "", fmt.Errorf("%q is not the ARN of a Roles Anywhere %s", a.arn, a.kind)
		}
		if m[1] != partition || m[2] != in.Region || m[3] != account {
			return "", fmt.Errorf("the %s %s is not in region %s of the role's account", a.kind, a.arn, in.Region)
		}
	}
	if in.Leaf.cert == nil || in.Leaf.key == nil {
		return "", errors.New("there is no certificate to sign in with")
	}
	if partition == "aws-cn" {
		return "amazonaws.com.cn", nil
	}
	return "amazonaws.com", nil
}

// newSessionRequest writes and signs the request. The signature is SigV4 with
// the certificate's key in place of a secret key, over the query, the body's
// hash and every header that is set here.
func newSessionRequest(ctx context.Context, base string, in SessionInput, now time.Time) (*http.Request, error) {
	body := fmt.Appendf(nil, `{"durationSeconds":%d}`, sessionSeconds)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/sessions", bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("the address of IAM Roles Anywhere is malformed")
	}
	// Encode sorts by name, as the signature needs. It writes a space as "+",
	// which SigV4 does not know; an ARN that passed check has none.
	query := url.Values{"profileArn": {in.ProfileARN}, "roleArn": {in.RoleARN}, "trustAnchorArn": {in.AnchorARN}}.Encode()
	req.URL.RawQuery = query

	date := now.Format(amzDate)
	cert := base64.StdEncoding.EncodeToString(in.Leaf.cert.Raw)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Amz-Date", date)
	req.Header.Set("X-Amz-X509", cert)

	const signedHeaders = "content-type;host;x-amz-date;x-amz-x509"
	canonical := strings.Join([]string{
		http.MethodPost,
		req.URL.EscapedPath(),
		query,
		"content-type:application/json",
		"host:" + req.URL.Host,
		"x-amz-date:" + date,
		"x-amz-x509:" + cert,
		"",
		signedHeaders,
		hexSHA256(body),
	}, "\n")
	scope := date[:8] + "/" + in.Region + "/" + signService + "/aws4_request"
	digest := sha256.Sum256([]byte(signAlgorithm + "\n" + date + "\n" + scope + "\n" + hexSHA256([]byte(canonical))))
	signature, err := ecdsa.SignASN1(rand.Reader, in.Leaf.key, digest[:])
	if err != nil {
		return nil, errors.New("the request could not be signed")
	}
	req.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		signAlgorithm, in.Leaf.cert.SerialNumber, scope, signedHeaders, hex.EncodeToString(signature)))
	return req, nil
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// refusedStatus tells a no from "not now": a timeout or too many requests says
// nothing about the certificate.
func refusedStatus(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

// refusalReason is AWS's own words, made fit for a page: one short line of
// printable ASCII.
func refusalReason(resp *http.Response, body []byte) string {
	var said struct {
		Message string `json:"message"`
	}
	if len(body) <= maxReply {
		json.Unmarshal(body, &said) // what is not JSON leaves the message empty
	}
	kind, _, _ := strings.Cut(resp.Header.Get("X-Amzn-ErrorType"), ":")
	parts := []string{}
	for _, s := range []string{kind, said.Message} {
		if s = printable(s); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("HTTP %d, with no reason given", resp.StatusCode)
	}
	return strings.Join(parts, ": ")
}

func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s[:min(len(s), maxReason)])
}

// readSession takes the credential out of the answer. Its errors never quote
// the answer, which holds the credential.
func readSession(body []byte, in SessionInput, now time.Time) (Session, error) {
	var out struct {
		CredentialSet []struct {
			RoleARN     string `json:"roleArn"`
			Credentials struct {
				AccessKeyID     string `json:"accessKeyId"`
				SecretAccessKey string `json:"secretAccessKey"`
				SessionToken    string `json:"sessionToken"`
				Expiration      string `json:"expiration"`
			} `json:"credentials"`
		} `json:"credentialSet"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return Session{}, errors.New("the answer of IAM Roles Anywhere cannot be read")
	}
	if n := len(out.CredentialSet); n != 1 {
		return Session{}, fmt.Errorf("IAM Roles Anywhere gave %d credentials, not one", n)
	}
	got := out.CredentialSet[0]
	if got.RoleARN != in.RoleARN {
		return Session{}, errors.New("IAM Roles Anywhere gave a credential for another role than the one asked for")
	}
	cr := got.Credentials
	if cr.AccessKeyID == "" || cr.SecretAccessKey == "" || cr.SessionToken == "" {
		return Session{}, errors.New("IAM Roles Anywhere gave a credential with a part missing")
	}
	expires, err := time.Parse(time.RFC3339, cr.Expiration)
	if err != nil {
		return Session{}, errors.New("IAM Roles Anywhere gave a credential without a readable end")
	}
	if life := expires.Sub(now); life <= 0 || life > maxSessionLife {
		return Session{}, fmt.Errorf("IAM Roles Anywhere gave a credential that lasts %s, not 15 minutes", life.Round(time.Second))
	}
	return Session{
		AccessKeyID: cr.AccessKeyID, SecretAccessKey: NewSecret(cr.SecretAccessKey), SessionToken: NewSecret(cr.SessionToken),
		Expires: expires, RoleARN: got.RoleARN, Serial: in.Leaf.Serial(),
	}, nil
}
