// Package rafake stands in for AWS IAM Roles Anywhere in tests. It answers
// CreateSession only, and checks what AWS checks before it does: the signature
// over the request as it arrived, the certificate's chain, dates and uses, the
// profile's list of roles, and the role's trust policy. It shares no code
// with the client it tests, so that one mistake cannot hide in both.
package rafake

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	algorithm  = "AWS4-X509-ECDSA-SHA256"
	dateLayout = "20060102T150405Z"
	maxSkew    = 5 * time.Minute
)

// Anchor is a trust anchor: an authority's certificate, and whether the anchor
// was switched off.
type Anchor struct {
	CertPEM  string
	Disabled bool
}

// Profile is a Roles Anywhere profile: the roles it opens, and the longest
// session it gives (0 = one hour, the default in AWS).
type Profile struct {
	Roles    []string
	Seconds  int
	Disabled bool
}

// Issued is one session the service gave.
type Issued struct {
	RoleARN     string
	CN          string
	SessionName string // the certificate's serial number in hex, as in CloudTrail
	Expires     time.Time
}

// Service is the fake. Every map is keyed by ARN; set the fields before the
// first request.
type Service struct {
	Region   string
	Now      func() time.Time // nil = time.Now
	Anchors  map[string]Anchor
	Profiles map[string]Profile
	Roles    map[string]string // the role's trust policy, JSON

	mu     sync.Mutex
	issued []Issued
}

// Issued returns the sessions given so far, oldest first.
func (s *Service) Issued() []Issued {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.issued)
}

// refusal is an answer other than 201, with AWS's name for it.
type refusal struct {
	status    int
	kind, why string
}

func denied(format string, args ...any) *refusal {
	return &refusal{http.StatusForbidden, "AccessDeniedException", fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) *refusal {
	return &refusal{http.StatusBadRequest, "ValidationException", fmt.Sprintf(format, args...)}
}

func notFound(what string) *refusal {
	return &refusal{http.StatusNotFound, "ResourceNotFoundException", what + " not found"}
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	now = now.UTC().Truncate(time.Second)
	w.Header().Set("Date", now.Format(http.TimeFormat))
	w.Header().Set("Content-Type", "application/json")
	reply, no := s.createSession(r, now)
	if no != nil {
		w.Header().Set("X-Amzn-ErrorType", no.kind)
		w.WriteHeader(no.status)
		json.NewEncoder(w).Encode(map[string]string{"message": no.why})
		return
	}
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(reply)
}

func (s *Service) createSession(r *http.Request, now time.Time) (any, *refusal) {
	if r.Method != http.MethodPost || r.URL.Path != "/sessions" {
		return nil, notFound("operation")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return nil, invalid("the body cannot be read")
	}
	leaf, no := s.authenticate(r, body, now)
	if no != nil {
		return nil, no
	}
	q := r.URL.Query()
	anchorARN, profileARN, roleARN := q.Get("trustAnchorArn"), q.Get("profileArn"), q.Get("roleArn")
	anchor, ok := s.Anchors[anchorARN]
	if !ok {
		return nil, notFound("trust anchor")
	}
	// AWS documents that a disabled anchor or profile gives no session, not
	// the words it says so with.
	if anchor.Disabled {
		return nil, denied("the trust anchor is disabled")
	}
	if no := checkChain(leaf, anchor.CertPEM, now); no != nil {
		return nil, no
	}
	profile, ok := s.Profiles[profileARN]
	if !ok {
		return nil, notFound("profile")
	}
	if profile.Disabled {
		return nil, denied("the profile is disabled")
	}
	if !slices.Contains(profile.Roles, roleARN) {
		return nil, denied("the role is not on the profile's list")
	}
	cn := leaf.Subject.CommonName
	if err := allows(s.Roles[roleARN], cn, anchorARN); err != nil {
		return nil, denied("%v", err)
	}

	var in struct {
		DurationSeconds *int    `json:"durationSeconds"`
		RoleSessionName *string `json:"roleSessionName"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, invalid("the body is not JSON")
	}
	if in.RoleSessionName != nil {
		return nil, denied("the profile does not accept a role session name")
	}
	seconds := profile.Seconds
	if seconds == 0 {
		seconds = 3600
	}
	if in.DurationSeconds != nil {
		if *in.DurationSeconds < 900 || *in.DurationSeconds > 43200 {
			return nil, invalid("durationSeconds must be between 900 and 43200")
		}
		seconds = min(seconds, *in.DurationSeconds)
	}

	got := Issued{RoleARN: roleARN, CN: cn, SessionName: hex.EncodeToString(leaf.SerialNumber.Bytes()), Expires: now.Add(time.Duration(seconds) * time.Second)}
	s.mu.Lock()
	s.issued = append(s.issued, got)
	s.mu.Unlock()
	return map[string]any{
		"credentialSet": []any{map[string]any{
			"assumedRoleUser": map[string]string{"arn": strings.Replace(strings.Replace(roleARN, ":iam:", ":sts:", 1), ":role/", ":assumed-role/", 1) + "/" + got.SessionName},
			"credentials": map[string]string{
				"accessKeyId": "FAKE" + strings.ToUpper(random(8)), "secretAccessKey": random(20), "sessionToken": random(60),
				"expiration": got.Expires.Format(time.RFC3339),
			},
			"packedPolicySize": 10,
			"roleArn":          roleARN,
			"sourceIdentity":   "CN=" + cn,
		}},
		"subjectArn": "arn:aws:rolesanywhere:" + s.Region + ":123456789012:subject/00000000-0000-4000-8000-00000000000f",
	}, nil
}

func random(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// authenticate checks the request's signature and returns the certificate that
// made it. Whether that certificate is trusted is checkChain's question.
func (s *Service) authenticate(r *http.Request, body []byte, now time.Time) (*x509.Certificate, *refusal) {
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), algorithm+" ")
	if !ok {
		return nil, denied("the Authorization header is missing or names another algorithm")
	}
	part := map[string]string{}
	for _, p := range strings.Split(rest, ", ") {
		k, v, _ := strings.Cut(p, "=")
		part[k] = v
	}
	signed := strings.Split(part["SignedHeaders"], ";")
	for _, h := range []string{"host", "x-amz-date", "x-amz-x509"} {
		if !slices.Contains(signed, h) {
			return nil, denied("%s is not among the signed headers", h)
		}
	}
	if !slices.IsSorted(signed) {
		return nil, denied("the signed headers are not in order")
	}

	der, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Amz-X509"))
	if err != nil {
		return nil, denied("the certificate is not base64")
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, denied("the certificate cannot be read")
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, denied("the certificate's key does not fit the algorithm")
	}

	stamp := r.Header.Get("X-Amz-Date")
	at, err := time.Parse(dateLayout, stamp)
	if err != nil {
		return nil, denied("X-Amz-Date is missing or malformed")
	}
	if d := now.Sub(at); d > maxSkew {
		return nil, denied("Signature expired: %s is now earlier than %s", stamp, now.Add(-maxSkew).Format(dateLayout))
	} else if d < -maxSkew {
		return nil, denied("Signature not yet current: %s is still later than %s", stamp, now.Add(maxSkew).Format(dateLayout))
	}
	scope := stamp[:8] + "/" + s.Region + "/rolesanywhere/aws4_request"
	if part["Credential"] != leaf.SerialNumber.String()+"/"+scope {
		return nil, denied("the credential is not the certificate's serial number with the scope %s", scope)
	}

	canonical, err := canonicalRequest(r, signed, body)
	if err != nil {
		return nil, denied("%v", err)
	}
	sum := sha256.Sum256([]byte(canonical))
	toSign := sha256.Sum256([]byte(algorithm + "\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])))
	sig, err := hex.DecodeString(part["Signature"])
	if err != nil || !ecdsa.VerifyASN1(pub, toSign[:], sig) {
		return nil, denied("the request signature does not match")
	}
	return leaf, nil
}

// canonicalRequest writes the request down as SigV4 does, from what arrived.
func canonicalRequest(r *http.Request, signed []string, body []byte) (string, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", errors.New("the query cannot be read")
	}
	var b strings.Builder
	b.WriteString(r.Method + "\n" + r.URL.EscapedPath() + "\n" + strings.ReplaceAll(query.Encode(), "+", "%20") + "\n")
	for _, h := range signed {
		var value string
		switch h {
		case "host": // net/http takes these two out of the header map
			value = r.Host
		case "content-length":
			value = strconv.FormatInt(r.ContentLength, 10)
		default:
			values := r.Header.Values(h)
			if len(values) == 0 {
				return "", fmt.Errorf("the signed header %s is not in the request", h)
			}
			value = strings.Join(values, ",")
		}
		b.WriteString(h + ":" + strings.Join(strings.Fields(value), " ") + "\n")
	}
	sum := sha256.Sum256(body)
	b.WriteString("\n" + strings.Join(signed, ";") + "\n" + hex.EncodeToString(sum[:]))
	return b.String(), nil
}

func checkChain(leaf *x509.Certificate, anchorPEM string, now time.Time) *refusal {
	block, _ := pem.Decode([]byte(anchorPEM))
	if block == nil {
		return denied("the trust anchor holds no certificate")
	}
	anchor, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return denied("the trust anchor's certificate cannot be read")
	}
	// Verify does not ask this of a root.
	if !anchor.BasicConstraintsValid || !anchor.IsCA || anchor.KeyUsage&x509.KeyUsageCertSign == 0 {
		return denied("the trust anchor is not a certificate authority (CA:true and keyCertSign)")
	}
	if leaf.Version != 3 || leaf.IsCA {
		return denied("the certificate must be X.509v3 with CA:false")
	}
	if leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return denied("the certificate's key usage lacks digitalSignature")
	}
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return denied("the certificate has expired or is not valid yet")
	}
	for _, c := range []*x509.Certificate{leaf, anchor} {
		switch c.SignatureAlgorithm {
		case x509.ECDSAWithSHA256, x509.ECDSAWithSHA384, x509.ECDSAWithSHA512,
			x509.SHA256WithRSA, x509.SHA384WithRSA, x509.SHA512WithRSA:
		default:
			return denied("the certificate is signed with a weak algorithm")
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(anchor)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return denied("the certificate does not lead to the trust anchor")
	}
	return nil
}
