package unattended

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/unattended/rafake"
)

const (
	testAnchor  = "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/00000000-0000-4000-8000-000000000001"
	otherAnchor = "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/00000000-0000-4000-8000-000000000002"
	testProfile = "arn:aws:rolesanywhere:eu-west-1:123456789012:profile/00000000-0000-4000-8000-000000000003"
	demoRole    = "arn:aws:iam::123456789012:role/agentbox-app-demo-0a1b2c3d"
	otherRole   = "arn:aws:iam::123456789012:role/agentbox-app-other-0a1b2c3d"
	unlisted    = "arn:aws:iam::123456789012:role/agentbox-app-unlisted-0a1b2c3d"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// world is one CA, its anchor in the fake service, and a client that reaches it.
type world struct {
	ca     *CA
	svc    *rafake.Service
	client Client
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ca := newCA(t)
	svc := &rafake.Service{
		Region:   "eu-west-1",
		Now:      func() time.Time { return t0 },
		Anchors:  map[string]rafake.Anchor{testAnchor: {CertPEM: ca.CertPEM()}, otherAnchor: {CertPEM: ca.CertPEM()}},
		Profiles: map[string]rafake.Profile{testProfile: {Roles: []string{demoRole, otherRole}, Seconds: 900}},
		Roles: map[string]string{
			demoRole:  rafake.TrustPolicy("culibox-app-demo", testAnchor),
			otherRole: rafake.TrustPolicy("culibox-app-other", testAnchor),
			unlisted:  rafake.TrustPolicy("culibox-app-demo", testAnchor),
		},
	}
	srv := httptest.NewServer(svc)
	t.Cleanup(srv.Close)
	return &world{ca: ca, svc: svc, client: Client{HTTP: srv.Client(), Endpoint: srv.URL}}
}

func (w *world) input(t *testing.T) SessionInput {
	return SessionInput{Region: "eu-west-1", AnchorARN: testAnchor, ProfileARN: testProfile, RoleARN: demoRole, Leaf: newLeaf(t, w.ca, "demo", t0)}
}

func TestCreateSession(t *testing.T) {
	w := newWorld(t)
	in := w.input(t)
	s, err := w.client.CreateSession(context.Background(), in, t0)
	if err != nil {
		t.Fatal(err)
	}
	if s.AccessKeyID == "" || s.SecretAccessKey.Reveal() == "" || s.SessionToken.Reveal() == "" {
		t.Errorf("a part of the credential is missing: %v", s)
	}
	if !s.Expires.Equal(t0.Add(15*time.Minute)) || s.RoleARN != demoRole || s.Serial != in.Leaf.Serial() {
		t.Errorf("got %v", s)
	}
	if got := w.svc.Issued(); len(got) != 1 || got[0].SessionName != in.Leaf.Serial() || got[0].RoleARN != demoRole {
		t.Errorf("the service issued %+v", got)
	}
}

// madeLeaf is a certificate of the CA with one thing changed.
func madeLeaf(t *testing.T, ca *CA, change func(*x509.Certificate)) Leaf {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(77), Subject: pkix.Name{CommonName: "culibox-app-demo"},
		NotBefore: t0.Add(-time.Minute), NotAfter: t0.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	change(tpl)
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return Leaf{cert: c, key: key}
}

func TestCreateSessionRefused(t *testing.T) {
	// onWire changes the request after it was signed.
	onWire := func(w *world, change func(*http.Request)) {
		next := w.client.HTTP.Transport
		w.client.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			change(r)
			return next.RoundTrip(r)
		})}
	}
	for name, c := range map[string]struct {
		change func(t *testing.T, w *world, in *SessionInput, now *time.Time)
		want   error
		says   string
	}{
		"role not on the profile's list": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { in.RoleARN = unlisted }, ErrRefused, "profile"},
		"role that trusts another name":  {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { in.RoleARN = otherRole }, ErrRefused, "trust"},
		"leaf of another app": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf = newLeaf(t, w.ca, "other", t0)
		}, ErrRefused, "trust"},
		"role that trusts another anchor": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { in.AnchorARN = otherAnchor }, ErrRefused, "trust"},
		"certificate of another authority": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf = newLeaf(t, newCA(t), "demo", t0)
		}, ErrRefused, "certificate"},
		"unknown profile": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.ProfileARN = strings.Replace(testProfile, "0003", "0009", 1)
		}, ErrRefused, "profile"},
		"disabled anchor": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			w.svc.Anchors[testAnchor] = rafake.Anchor{CertPEM: w.ca.CertPEM(), Disabled: true}
		}, ErrRefused, "anchor is disabled"},
		"disabled profile": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			w.svc.Profiles[testProfile] = rafake.Profile{Roles: []string{demoRole}, Disabled: true}
		}, ErrRefused, "profile is disabled"},
		"role whose trust lacks an action": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			w.svc.Roles[demoRole] = strings.Replace(w.svc.Roles[demoRole], `"sts:TagSession",`, "", 1)
		}, ErrRefused, "sts:TagSession"},
		"changed query": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			w.svc.Roles[otherRole] = rafake.TrustPolicy("culibox-app-demo", testAnchor)
			onWire(w, func(r *http.Request) {
				q := r.URL.Query()
				q.Set("roleArn", otherRole)
				r.URL.RawQuery = q.Encode()
			})
		}, ErrRefused, "signature"},
		"changed body": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			onWire(w, func(r *http.Request) {
				b := `{"durationSeconds":901}`
				r.Body, r.ContentLength = io.NopCloser(strings.NewReader(b)), int64(len(b))
			})
		}, ErrRefused, "signature"},
		"changed certificate": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf.cert = newLeaf(t, w.ca, "demo", t0).cert
		}, ErrRefused, "signature"},
		"signed for another region": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { w.svc.Region = "eu-west-2" }, ErrRefused, "scope"},
		"date not signed": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			onWire(w, func(r *http.Request) {
				r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), "x-amz-date;", "", 1))
			})
		}, ErrRefused, "signed headers"},
		"expired leaf": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf = madeLeaf(t, w.ca, func(c *x509.Certificate) { c.NotAfter = t0.Add(-time.Second) })
		}, ErrRefused, "expired"},
		"leaf that may not sign": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf = madeLeaf(t, w.ca, func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageKeyEncipherment })
		}, ErrRefused, "digitalSignature"},
		"leaf that is an authority": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			in.Leaf = madeLeaf(t, w.ca, func(c *x509.Certificate) { c.IsCA = true })
		}, ErrRefused, "CA"},
		"anchor that is no authority": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) {
			l := madeLeaf(t, w.ca, func(*x509.Certificate) {})
			w.svc.Anchors[testAnchor] = rafake.Anchor{CertPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: l.cert.Raw}))}
		}, ErrRefused, "anchor"},
		"clock 20 minutes behind": {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { *now = t0.Add(-20 * time.Minute) }, ErrClock, "20 minutes behind"},
		"clock 20 minutes ahead":  {func(t *testing.T, w *world, in *SessionInput, now *time.Time) { *now = t0.Add(20 * time.Minute) }, ErrClock, "20 minutes ahead"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			in, now := w.input(t), t0
			c.change(t, w, &in, &now)
			s, err := w.client.CreateSession(context.Background(), in, now)
			if !errors.Is(err, c.want) {
				t.Fatalf("CreateSession = %v, %v; want %v", s, err, c.want)
			}
			if s != (Session{}) {
				t.Error("a refusal came with a session")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("the reason %q does not say %q", err, c.says)
			}
			if len(w.svc.Issued()) != 0 {
				t.Error("the service issued a credential")
			}
			noSecret(t, "the error", err.Error(), w.ca)
			noKey(t, "the error", err.Error(), in.Leaf.key)
		})
	}
}

// answer is a good reply of the service with the given parts put in.
func answer(role, token, expiration string) string {
	return fmt.Sprintf(`{"credentialSet":[{"credentials":{"accessKeyId":"FAKEID","secretAccessKey":"the-secret-part","sessionToken":%q,"expiration":%q},"roleArn":%q}]}`,
		token, expiration, role)
}

func TestCreateSessionBadAnswers(t *testing.T) {
	const good = "2026-12-24T10:15:00Z"
	secretInError := `{"credentialSet":[{"credentials":{"accessKeyId":["the-secret-part"],"sessionToken":"the-token-part"}}]}`
	for name, c := range map[string]struct {
		status int
		body   string
		ok     bool
	}{
		"good":                      {201, answer(demoRole, "the-token-part", good), true},
		"16 minutes":                {201, answer(demoRole, "the-token-part", "2026-12-24T10:16:00Z"), true},
		"another role":              {201, answer(otherRole, "the-token-part", good), false},
		"no role":                   {201, answer("", "the-token-part", good), false},
		"no token":                  {201, answer(demoRole, "", good), false},
		"no expiry":                 {201, answer(demoRole, "the-token-part", ""), false},
		"expiry past 16 minutes":    {201, answer(demoRole, "the-token-part", "2026-12-24T10:16:01Z"), false},
		"expiry an hour away":       {201, answer(demoRole, "the-token-part", "2026-12-24T11:00:00Z"), false},
		"already over":              {201, answer(demoRole, "the-token-part", "2026-12-24T10:00:00Z"), false},
		"no secret":                 {201, strings.Replace(answer(demoRole, "the-token-part", good), "the-secret-part", "", 1), false},
		"no key id":                 {201, strings.Replace(answer(demoRole, "the-token-part", good), "FAKEID", "", 1), false},
		"no credential":             {201, `{"credentialSet":[]}`, false},
		"two credentials":           {201, strings.Replace(answer(demoRole, "the-token-part", good), `[{`, `[{},{`, 1), false},
		"not JSON":                  {201, "the-secret-part", false},
		"wrong JSON types":          {201, secretInError, false},
		"over 64 KB":                {201, answer(demoRole, "the-token-part", good) + strings.Repeat(" ", 64<<10), false},
		"200 instead of 201":        {200, answer(demoRole, "the-token-part", good), false},
		"HTTP 500":                  {500, `{"message":"the-secret-part"}`, false},
		"too many requests":         {429, `{"message":"slow down"}`, false},
		"redirect":                  {307, "", false},
		"refusal over 64 KB":        {403, strings.Repeat("x", 65<<10), false},
		"refusal that is not JSON":  {403, "<html>", false},
		"refusal with odd letters":  {403, `{"message":"no\u001b[31m way\nx"}`, false},
		"refusal with a long story": {403, `{"message":"` + strings.Repeat("y", 5000) + `"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				calls++
				rw.Header().Set("Date", t0.Format(http.TimeFormat))
				rw.Header().Set("Location", "/elsewhere")
				rw.WriteHeader(c.status)
				io.WriteString(rw, c.body)
			}))
			defer srv.Close()
			w := newWorld(t)
			s, err := Client{HTTP: srv.Client(), Endpoint: srv.URL}.CreateSession(context.Background(), w.input(t), t0)
			if calls != 1 {
				t.Errorf("%d calls, want 1", calls)
			}
			if c.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || s != (Session{}) {
				t.Fatalf("CreateSession = %v, %v", s, err)
			}
			if got, want := errors.Is(err, ErrRefused), c.status == 403; got != want {
				t.Errorf("is a refusal: %v, want %v (%v)", got, want, err)
			}
			if msg := err.Error(); strings.Contains(msg, "the-secret-part") || strings.Contains(msg, "the-token-part") ||
				strings.ContainsAny(msg, "\x1b\n") || len(msg) > 400 {
				t.Errorf("the error is not fit to show: %q", msg)
			}
		})
	}
}

// A clock that is a little off is one AWS accepts, so the end of the session is
// measured on the clock that set it.
func TestCreateSessionWithAClockALittleOff(t *testing.T) {
	for _, off := range []time.Duration{-4 * time.Minute, 4 * time.Minute} {
		w := newWorld(t)
		s, err := w.client.CreateSession(context.Background(), w.input(t), t0.Add(off))
		if err != nil {
			t.Errorf("off by %v: %v", off, err)
		} else if !s.Expires.Equal(t0.Add(15*time.Minute)) || !s.ExpiresHere.Equal(t0.Add(off+15*time.Minute)) {
			t.Errorf("off by %v: ends %v on AWS's clock, %v here", off, s.Expires, s.ExpiresHere)
		}
	}
}

// The end is a time of day: with a reading of the clock that stands still while the
// computer sleeps, a session that ended during the sleep would still look good.
func TestSessionEndCountsSleep(t *testing.T) {
	w := newWorld(t)
	now := time.Now()
	at := now.Add(t0.Sub(now)) // t0, with the reading that time.Now gives
	if at == at.Round(0) {
		t.Fatal("no monotonic reading to lose")
	}
	s, err := w.client.CreateSession(context.Background(), w.input(t), at)
	if err != nil || s.ExpiresHere != s.ExpiresHere.Round(0) {
		t.Errorf("%v, the end is %v", err, s.ExpiresHere)
	}
}

func TestCreateSessionChecksItsInputFirst(t *testing.T) {
	w := newWorld(t)
	w.client.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("a request went out to %s", r.URL)
		return nil, errors.New("no")
	})}
	for name, change := range map[string]func(*SessionInput){
		"region with a host in it":  func(in *SessionInput) { in.Region = "x.example.com/" },
		"region of nothing":         func(in *SessionInput) { in.Region = "" },
		"anchor in another region":  func(in *SessionInput) { in.AnchorARN = strings.Replace(testAnchor, "eu-west-1", "eu-west-2", 1) },
		"profile in another region": func(in *SessionInput) { in.ProfileARN = strings.Replace(testProfile, "eu-west-1", "eu-west-2", 1) },
		"role in another account":   func(in *SessionInput) { in.RoleARN = strings.Replace(demoRole, "123456789012", "111122223333", 1) },
		"role elsewhere":            func(in *SessionInput) { in.RoleARN = strings.Replace(demoRole, "arn:aws:", "arn:aws-cn:", 1) },
		"anchor and profile mixed":  func(in *SessionInput) { in.AnchorARN, in.ProfileARN = in.ProfileARN, in.AnchorARN },
		"no role":                   func(in *SessionInput) { in.RoleARN = "" },
		"no certificate":            func(in *SessionInput) { in.Leaf = Leaf{} },
	} {
		in := w.input(t)
		change(&in)
		if _, err := w.client.CreateSession(context.Background(), in, t0); err == nil || errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEndpointOfEachPartition(t *testing.T) {
	for _, c := range []struct{ partition, region, want string }{
		{"aws", "eu-west-1", "https://rolesanywhere.eu-west-1.amazonaws.com"},
		{"aws-us-gov", "us-gov-west-1", "https://rolesanywhere.us-gov-west-1.amazonaws.com"},
		{"aws-cn", "cn-north-1", "https://rolesanywhere.cn-north-1.amazonaws.com.cn"},
	} {
		in := SessionInput{Region: c.region, Leaf: newLeaf(t, newCA(t), "demo", t0),
			AnchorARN:  "arn:" + c.partition + ":rolesanywhere:" + c.region + ":123456789012:trust-anchor/00000000-0000-4000-8000-000000000001",
			ProfileARN: "arn:" + c.partition + ":rolesanywhere:" + c.region + ":123456789012:profile/00000000-0000-4000-8000-000000000003",
			RoleARN:    "arn:" + c.partition + ":iam::123456789012:role/agentbox-app-demo-0a1b2c3d"}
		got := ""
		cl := Client{HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			got = r.URL.Scheme + "://" + r.URL.Host
			return nil, errors.New("stopped here")
		})}}
		_, err := cl.CreateSession(context.Background(), in, t0)
		if err == nil || got != c.want {
			t.Errorf("%s: called %q (%v), want %q", c.partition, got, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "123456789012") {
			t.Errorf("the error repeats the whole address: %v", err)
		}
	}
}

func TestPlainHTTPOnlyToThisComputer(t *testing.T) {
	w := newWorld(t)
	for endpoint, ok := range map[string]bool{
		"https://rolesanywhere.example.com": true, "http://127.0.0.1:8080": true, "http://127.9.9.9": true, "http://[::1]:8080": true, "http://localhost:8080": true,
		"http://rolesanywhere.eu-west-1.amazonaws.com": false, "http://127.0.0.1.example.com": false, "http://localhost.example.com": false,
		"http://10.0.0.1": false, "http://0.0.0.0": false, "http://user@example.com": false, "ftp://127.0.0.1": false, "//127.0.0.1": false, "127.0.0.1:80": false, "http://": false,
	} {
		sent := false
		cl := Client{Endpoint: endpoint, HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			sent = true
			return nil, errors.New("stopped here")
		})}}
		if _, err := cl.CreateSession(context.Background(), w.input(t), t0); err == nil || sent != ok {
			t.Errorf("%s: a request went out: %v (%v), want %v", endpoint, sent, err, ok)
		}
	}
}
