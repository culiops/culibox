package boxattest

// Fixtures (public data, test only: the production trust root comes from TUF, never
// from testdata). Both were fetched on 2026-12-05.
//
//   - testdata/attestations-v0.54.1-linux-amd64.json is GitHub's attestations answer
//     for the culibox v0.54.1 linux/amd64 release tarball: one Sigstore v0.3 bundle,
//     build provenance (https://slsa.dev/provenance/v1) signed by
//     https://github.com/culiops/culibox/.github/workflows/release.yml@refs/tags/v0.54.1,
//     with a Rekor v1 entry and no RFC 3161 timestamp. Fetched with
//     curl -sS https://api.github.com/repos/culiops/culibox/attestations/sha256:8879893700f73cf37f30d1c58e32ed27718683043407463c204f2df49c7f0a78 -o internal/boxattest/testdata/attestations-v0.54.1-linux-amd64.json
//     After the fetch, its bundle_url value (a short-lived Azure SAS URL carrying a
//     sig= parameter) was replaced by https://example.invalid/bundle-url-redacted; the
//     field stays, next to the inline bundle, which is byte for byte as fetched.
//   - testdata/trusted_root.json is Sigstore's public-good trusted root, as published in
//     sigstore/root-signing. Fetched with
//     curl -sS -H "Accept: application/vnd.github.raw" "https://api.github.com/repos/sigstore/root-signing/contents/targets/trusted_root.json" -o internal/boxattest/testdata/trusted_root.json

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	fixtureDigest = "sha256:8879893700f73cf37f30d1c58e32ed27718683043407463c204f2df49c7f0a78"
	fixtureRef    = "ghcr.io/culiops/culibox@" + fixtureDigest
	fixtureSAN    = "https://github.com/culiops/culibox/.github/workflows/release.yml@refs/tags/v0.54.1"
	fixtureFile   = "testdata/attestations-v0.54.1-linux-amd64.json"
)

func TestBoxImageIdentity(t *testing.T) {
	id, err := BoxImageIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if id.SubjectAlternativeName.Regexp.String() != "" || id.Issuer.Regexp.String() != "" {
		t.Fatalf("the identity uses a regexp (SAN %q, issuer %q): it must match exactly",
			id.SubjectAlternativeName.Regexp.String(), id.Issuer.Regexp.String())
	}
	good := func() certificate.Summary {
		return certificate.Summary{
			SubjectAlternativeName: SignerWorkflow,
			Extensions: certificate.Extensions{
				Issuer:              OIDCIssuer,
				SourceRepositoryURI: SourceRepo,
				RunnerEnvironment:   "github-hosted",

				SourceRepositoryIdentifier:      SourceRepoID,
				SourceRepositoryOwnerIdentifier: SourceOwnerID,
			},
		}
	}
	if err := id.Verify(good()); err != nil {
		t.Fatalf("the box image workflow on main does not match: %v", err)
	}
	const wf = "https://github.com/culiops/culibox/.github/workflows/"
	bad := []struct {
		name string
		edit func(*certificate.Summary)
	}{
		{"dev branch", func(s *certificate.Summary) { s.SubjectAlternativeName = wf + "box-image.yml@refs/heads/dev" }},
		{"tag", func(s *certificate.Summary) { s.SubjectAlternativeName = wf + "box-image.yml@refs/tags/v1.0.0" }},
		{"release workflow", func(s *certificate.Summary) { s.SubjectAlternativeName = wf + "release.yml@refs/heads/main" }},
		{"other owner", func(s *certificate.Summary) {
			s.SubjectAlternativeName = "https://github.com/evil/culibox/.github/workflows/box-image.yml@refs/heads/main"
		}},
		{"SAN with a suffix", func(s *certificate.Summary) { s.SubjectAlternativeName = SignerWorkflow + "x" }},
		{"other issuer", func(s *certificate.Summary) { s.Extensions.Issuer = "https://example.com" }},
		{"self-hosted runner", func(s *certificate.Summary) { s.Extensions.RunnerEnvironment = "self-hosted" }},
		{"no runner environment", func(s *certificate.Summary) { s.Extensions.RunnerEnvironment = "" }},
		{"other source repository", func(s *certificate.Summary) { s.Extensions.SourceRepositoryURI = "https://github.com/evil/culibox" }},
		{"other repository id", func(s *certificate.Summary) { s.Extensions.SourceRepositoryIdentifier = "1422895907" }},
		{"no repository id", func(s *certificate.Summary) { s.Extensions.SourceRepositoryIdentifier = "" }},
		{"other owner id", func(s *certificate.Summary) { s.Extensions.SourceRepositoryOwnerIdentifier = "122222196" }},
		{"no owner id", func(s *certificate.Summary) { s.Extensions.SourceRepositoryOwnerIdentifier = "" }},
	}
	for _, c := range bad {
		s := good()
		c.edit(&s)
		if err := id.Verify(s); err == nil {
			t.Errorf("%s: the identity matches %+v", c.name, s)
		}
	}
}

// statement is an in-toto statement about the sha256 digest hexDigest.
func statement(hexDigest, predicateType string) []byte {
	return []byte(`{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"ghcr.io/culiops/culibox","digest":{"sha256":"` +
		hexDigest + `"}}],"predicateType":"` + predicateType + `","predicate":{}}`)
}

// checkBound fails when s is longer than an Error() may be for kind, or holds a
// control or other non-printing rune.
func checkBound(t *testing.T, kind Kind, s string) {
	t.Helper()
	if n, limit := utf8.RuneCountInString(s), len(kind)+len(": ")+maxErrRunes; n > limit {
		t.Errorf("Error() is %d runes, over the bound %d", n, limit)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			t.Errorf("Error() holds the raw rune %U: %q", r, s)
			break
		}
	}
}

func TestCheckEntityVirtualSigstore(t *testing.T) {
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	sv, err := verify.NewVerifier(vs, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		t.Fatal(err)
	}
	san, err := verify.NewSANMatcher("good@culibox.test", "")
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := verify.NewIssuerMatcher(OIDCIssuer, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := verify.NewCertificateIdentity(san, issuer, certificate.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	hexDigest := strings.Repeat("ab", 32)
	digest, _ := hex.DecodeString(hexDigest)
	attest := func(t *testing.T, signer, oidcIssuer string, stmt []byte) verify.SignedEntity {
		t.Helper()
		e, err := vs.Attest(signer, oidcIssuer, stmt)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	wantKind := func(t *testing.T, err error, k Kind) *Error {
		t.Helper()
		e := kindOf(t, err)
		if e.Kind != k {
			t.Fatalf("kind = %q (%v), want %q", e.Kind, err, k)
		}
		checkBound(t, k, err.Error())
		return e
	}
	good := attest(t, "good@culibox.test", OIDCIssuer, statement(hexDigest, PredicateProvenance))

	t.Run("good", func(t *testing.T) {
		if err := checkEntity(sv, good, digest, id); err != nil {
			t.Fatalf("checkEntity = %v, want nil", err)
		}
	})
	t.Run("digest", func(t *testing.T) {
		e := attest(t, "good@culibox.test", OIDCIssuer, statement(strings.Repeat("cd", 32), PredicateProvenance))
		wantKind(t, checkEntity(sv, e, digest, id), Invalid)
	})
	t.Run("spdx", func(t *testing.T) {
		e := attest(t, "good@culibox.test", OIDCIssuer, statement(hexDigest, "https://spdx.dev/Document/v2.3"))
		if err := checkEntity(sv, e, digest, id); !errors.Is(err, errNotProvenance) {
			t.Fatalf("checkEntity = %v, want errNotProvenance", err)
		}
	})
	t.Run("signer", func(t *testing.T) {
		e := attest(t, "other@culibox.test", OIDCIssuer, statement(hexDigest, PredicateProvenance))
		err := checkEntity(sv, e, digest, id)
		wantKind(t, err, WrongSigner)
		if !strings.Contains(err.Error(), `"other@culibox.test"`) {
			t.Errorf("error %q does not name the signer", err)
		}
	})
	t.Run("issuer", func(t *testing.T) {
		e := attest(t, "good@culibox.test", "https://example.com", statement(hexDigest, PredicateProvenance))
		err := checkEntity(sv, e, digest, id)
		wantKind(t, err, WrongSigner)
		if !strings.Contains(err.Error(), "example.com") {
			t.Errorf("error %q does not name the issuer", err)
		}
	})
	t.Run("sct", func(t *testing.T) {
		prod, err := verify.NewVerifier(vs, productionOptions()...)
		if err != nil {
			t.Fatal(err)
		}
		// VirtualSigstore's certificates carry no SCT: production options must refuse
		// the entity the test verifier accepts.
		wantKind(t, checkEntity(prod, good, digest, id), Invalid)
	})
	t.Run("message signature", func(t *testing.T) {
		// A signature over the digest itself, with no statement: from the right
		// signer and for the right digest, but not build provenance.
		art := []byte("x")
		sum := sha256.Sum256(art)
		e, err := vs.Sign("good@culibox.test", OIDCIssuer, art)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkEntity(sv, e, sum[:], id); !errors.Is(err, errNotProvenance) {
			t.Fatalf("checkEntity = %v, want errNotProvenance", err)
		}
	})
	t.Run("hostile SAN is bounded and escaped", func(t *testing.T) {
		hostile := "evil\n\x1b[31m" + strings.Repeat("a", 5000) + "@culibox.test"
		e := attest(t, hostile, OIDCIssuer, statement(hexDigest, PredicateProvenance))
		err := checkEntity(sv, e, digest, id)
		wantKind(t, err, WrongSigner)
		if s := err.Error(); !strings.Contains(s, `evil\n\x1b[31m`) {
			t.Errorf("error %q does not show the SAN escaped", s)
		}
	})
}

// fixedTrust is a TrustSource that returns a root parsed from testdata.
type fixedTrust struct{ tm root.TrustedMaterial }

func (f fixedTrust) TrustedMaterial(context.Context) (root.TrustedMaterial, error) { return f.tm, nil }

func loadTrust(t *testing.T) fixedTrust {
	t.Helper()
	tr, err := root.NewTrustedRootFromPath("testdata/trusted_root.json")
	if err != nil {
		t.Fatal(err)
	}
	return fixedTrust{tr}
}

// failTrust fails the test when the verifier asks for a trust root.
type failTrust struct{ t *testing.T }

func (f failTrust) TrustedMaterial(context.Context) (root.TrustedMaterial, error) {
	f.t.Error("the trust root was requested")
	return nil, errors.New("no trust root in this test")
}

// releaseIdentity is the production identity with the fixture's signer as SAN.
func releaseIdentity(t *testing.T) verify.CertificateIdentity {
	t.Helper()
	id, err := BoxImageIdentity()
	if err != nil {
		t.Fatal(err)
	}
	id.SubjectAlternativeName.SubjectAlternativeName = fixtureSAN
	return id
}

// serveAttestations answers every attestations request with body and counts requests.
func serveAttestations(t *testing.T, body []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/repos/culiops/culibox/attestations/sha256:") {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// fixtureAttestation is the fixture's one attestation, raw.
func fixtureAttestation(t *testing.T) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(fixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Attestations []json.RawMessage }
	if err := json.Unmarshal(b, &list); err != nil || len(list.Attestations) != 1 {
		t.Fatalf("fixture: %v, %d attestations", err, len(list.Attestations))
	}
	return list.Attestations[0]
}

// tampered is att with one base64 character of its DSSE payload changed; the payload
// still decodes.
func tampered(t *testing.T, att json.RawMessage) json.RawMessage {
	t.Helper()
	var a struct {
		Bundle struct {
			DsseEnvelope struct{ Payload string } `json:"dsseEnvelope"`
		} `json:"bundle"`
	}
	if err := json.Unmarshal(att, &a); err != nil {
		t.Fatal(err)
	}
	p := a.Bundle.DsseEnvelope.Payload
	if p == "" || bytes.Count(att, []byte(p)) != 1 {
		t.Fatal("the fixture's payload is not one unique string")
	}
	i := len(p) / 2
	c := byte('A')
	if p[i] == 'A' {
		c = 'B'
	}
	q := p[:i] + string(c) + p[i+1:]
	if _, err := base64.StdEncoding.DecodeString(q); err != nil {
		t.Fatalf("the tampered payload no longer decodes: %v", err)
	}
	return bytes.Replace(att, []byte(p), []byte(q), 1)
}

func listOf(atts ...json.RawMessage) []byte {
	b, _ := json.Marshal(map[string][]json.RawMessage{"attestations": atts})
	return b
}

func newTestVerifier(srv *httptest.Server, trust TrustSource, id verify.CertificateIdentity) *Verifier {
	return &Verifier{Client: srv.Client(), API: srv.URL, Trust: trust, identity: id, options: productionOptions()}
}

func TestVerifyRealBundle(t *testing.T) {
	trust := loadTrust(t)
	att := fixtureAttestation(t)
	ctx := context.Background()

	srv, _ := serveAttestations(t, listOf(att))
	t.Run("release signer", func(t *testing.T) {
		if err := newTestVerifier(srv, trust, releaseIdentity(t)).Verify(ctx, fixtureRef); err != nil {
			t.Fatalf("Verify = %v, want nil", err)
		}
	})
	t.Run("box image signer", func(t *testing.T) {
		id, err := BoxImageIdentity()
		if err != nil {
			t.Fatal(err)
		}
		err = newTestVerifier(srv, trust, id).Verify(ctx, fixtureRef)
		if e := kindOf(t, err); e.Kind != WrongSigner {
			t.Fatalf("kind = %q (%v), want %q", e.Kind, err, WrongSigner)
		}
		if !strings.Contains(err.Error(), "release.yml@refs/tags/v0.54.1") {
			t.Errorf("error %q does not name the signer", err)
		}
		checkBound(t, WrongSigner, err.Error())
	})
	t.Run("other digest", func(t *testing.T) {
		ref := "ghcr.io/culiops/culibox@sha256:" + strings.Repeat("0", 63) + "1"
		err := newTestVerifier(srv, trust, releaseIdentity(t)).Verify(ctx, ref)
		if e := kindOf(t, err); e.Kind != Invalid {
			t.Fatalf("kind = %q (%v), want %q", e.Kind, err, Invalid)
		}
	})

	bad := tampered(t, att)
	t.Run("tampered payload", func(t *testing.T) {
		srv, _ := serveAttestations(t, listOf(bad))
		err := newTestVerifier(srv, trust, releaseIdentity(t)).Verify(ctx, fixtureRef)
		if e := kindOf(t, err); e.Kind != Invalid {
			t.Fatalf("kind = %q (%v), want %q", e.Kind, err, Invalid)
		}
	})
	t.Run("tampered then good", func(t *testing.T) {
		srv, _ := serveAttestations(t, listOf(bad, att))
		if err := newTestVerifier(srv, trust, releaseIdentity(t)).Verify(ctx, fixtureRef); err != nil {
			t.Fatalf("Verify = %v, want nil", err)
		}
	})
}

func TestVerifyAggregate(t *testing.T) {
	invalid := &Error{Kind: Invalid, Err: errors.New("an attestation does not verify")}
	wrong := &Error{Kind: WrongSigner, Err: errors.New("signed by someone else")}
	cases := []struct {
		name string
		errs []error
		want Kind
	}{
		{"not provenance", []error{errNotProvenance}, NoAttestation},
		{"not provenance, invalid", []error{errNotProvenance, invalid}, Invalid},
		{"invalid, wrong signer", []error{invalid, wrong}, WrongSigner},
		{"wrong signer, invalid", []error{wrong, invalid, errNotProvenance}, WrongSigner},
		{"unknown error", []error{errNotProvenance, errors.New("surprise")}, Invalid},
		{"none", nil, NoAttestation},
	}
	for _, c := range cases {
		e := pickKind(c.errs)
		if e == nil || e.Kind != c.want {
			t.Errorf("%s: pickKind = %v, want %q", c.name, e, c.want)
			continue
		}
		checkBound(t, e.Kind, e.Error())
	}
	if got := pickKind([]error{invalid, wrong}); got != wrong {
		t.Errorf("pickKind does not keep the wrong-signer cause: %v", got)
	}

	// firstPass: only a nil check passes (errNotProvenance never does), and a bundle
	// that does not parse is Invalid and never checked.
	var fixture struct {
		Bundle json.RawMessage `json:"bundle"`
	}
	if err := json.Unmarshal(fixtureAttestation(t), &fixture); err != nil {
		t.Fatal(err)
	}
	parses, garbage := fixture.Bundle, json.RawMessage(`"x"`)
	calls := 0
	returning := func(err error) func(*bundle.Bundle) error {
		return func(*bundle.Bundle) error { calls++; return err }
	}
	for _, c := range []struct {
		name  string
		raw   []json.RawMessage
		check func(*bundle.Bundle) error
		want  Kind // "" = pass
		calls int
	}{
		{"all not provenance", []json.RawMessage{parses, parses}, returning(errNotProvenance), NoAttestation, 2},
		{"garbage, then a pass", []json.RawMessage{garbage, parses}, returning(nil), "", 1},
		{"garbage only", []json.RawMessage{garbage}, returning(nil), Invalid, 0},
		{"a pass stops the loop", []json.RawMessage{parses, parses}, returning(nil), "", 1},
	} {
		calls = 0
		err := firstPass(c.raw, c.check)
		var e *Error
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: firstPass = %v, want nil", c.name, err)
		case c.want != "" && (!errors.As(err, &e) || e.Kind != c.want):
			t.Errorf("%s: firstPass = %v, want %q", c.name, err, c.want)
		}
		if calls != c.calls {
			t.Errorf("%s: %d checks, want %d", c.name, calls, c.calls)
		}
	}

	// A bundle that is not a Sigstore bundle counts as Invalid.
	trust := loadTrust(t)
	att := fixtureAttestation(t)
	notBundle := json.RawMessage(`{"bundle":{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}}`)
	notJSONBundle := json.RawMessage(`{"bundle":"x"}`)
	boxID, err := BoxImageIdentity()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, c := range []struct {
		name string
		atts []json.RawMessage
		id   verify.CertificateIdentity
		want Kind // "" = pass
	}{
		{"not a bundle", []json.RawMessage{notBundle}, releaseIdentity(t), Invalid},
		{"a string bundle", []json.RawMessage{notJSONBundle}, releaseIdentity(t), Invalid},
		{"not a bundle, then wrong signer", []json.RawMessage{notBundle, att}, boxID, WrongSigner},
		{"not a bundle, then good", []json.RawMessage{notBundle, att}, releaseIdentity(t), ""},
	} {
		srv, _ := serveAttestations(t, listOf(c.atts...))
		err := newTestVerifier(srv, trust, c.id).Verify(ctx, fixtureRef)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: Verify = %v, want nil", c.name, err)
			}
			continue
		}
		var e *Error
		if !errors.As(err, &e) || e.Kind != c.want {
			t.Errorf("%s: Verify = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestVerifyRefusesOtherRefs(t *testing.T) {
	srv, hits := serveAttestations(t, listOf(fixtureAttestation(t)))
	v := newTestVerifier(srv, failTrust{t}, releaseIdentity(t))
	for _, ref := range []string{
		"ghcr.io/culiops/agent-box@sha256:" + strings.Repeat("a", 64),
		"ghcr.io/culiops/culibox:base",
		"",
		"ghcr.io/culiops/culibox@sha256:" + strings.Repeat("A", 64),
		"ghcr.io/culiops/culibox@sha256:" + strings.Repeat("a", 63),
		fixtureRef + "\n",
		fixtureDigest, // a bare digest: only the ref check refuses it
	} {
		err := v.Verify(context.Background(), ref)
		var e *Error
		if !errors.As(err, &e) || e.Kind != Unexpected {
			t.Errorf("Verify(%q) = %v, want %q", ref, err, Unexpected)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d API requests, want 0", n)
	}
}

func TestVerify404NeedsNoTrustRoot(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	v := newTestVerifier(srv, failTrust{t}, releaseIdentity(t))
	err := v.Verify(context.Background(), fixtureRef)
	if e := kindOf(t, err); e.Kind != NoAttestation {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, NoAttestation)
	}
}

// errTrust is a TrustSource that fails with err.
type errTrust struct{ err error }

func (e errTrust) TrustedMaterial(context.Context) (root.TrustedMaterial, error) { return nil, e.err }

func TestVerifyTrustRootError(t *testing.T) {
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	unreachable := &Error{Kind: Unreachable, Host: "tuf.example:443"}
	err := newTestVerifier(srv, errTrust{unreachable}, releaseIdentity(t)).Verify(context.Background(), fixtureRef)
	if err != unreachable {
		t.Errorf("an *Error from the trust source = %v, want it as it is", err)
	}
	err = newTestVerifier(srv, errTrust{errors.New("tuf: bad\nmetadata")}, releaseIdentity(t)).Verify(context.Background(), fixtureRef)
	e := kindOf(t, err)
	if e.Kind != Unexpected {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, Unexpected)
	}
	if want := `the Sigstore trust root is not available: "tuf: bad\nmetadata"`; !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Error() = %q, want the suffix %q", err, want)
	}
	checkBound(t, Unexpected, err.Error())
}

func TestVerifyUnconfigured(t *testing.T) {
	srv, hits := serveAttestations(t, listOf(fixtureAttestation(t)))
	full := newTestVerifier(srv, loadTrust(t), releaseIdentity(t))
	for name, v := range map[string]*Verifier{
		"zero":        {},
		"no client":   {API: srv.URL, Trust: full.Trust, identity: full.identity, options: full.options},
		"no trust":    {Client: full.Client, API: srv.URL, identity: full.identity, options: full.options},
		"no identity": {Client: full.Client, API: srv.URL, Trust: full.Trust, options: full.options},
		"no options":  {Client: full.Client, API: srv.URL, Trust: full.Trust, identity: full.identity},
	} {
		err := v.Verify(context.Background(), fixtureRef)
		var e *Error
		if !errors.As(err, &e) || e.Kind != Unexpected {
			t.Errorf("%s: Verify = %v, want %q", name, err, Unexpected)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d API requests, want 0", n)
	}
}

// TestErrorBounded: every Kind's Error() keeps the cause within maxErrRunes and never
// prints a control rune raw, whatever the cause holds.
func TestErrorBounded(t *testing.T) {
	cause := errors.New("\n\x1b[31m\u202e" + strings.Repeat("é", 5000))
	for _, k := range []Kind{NoAttestation, WrongSigner, Invalid, Unreachable, RateLimited, Unexpected} {
		s := (&Error{Kind: k, Err: cause}).Error()
		checkBound(t, k, s)
		if !strings.HasPrefix(s, string(k)) {
			t.Errorf("%s: Error() = %q lacks the kind", k, s)
		}
	}
	short := (&Error{Kind: Invalid, Err: errors.New("bad sig")}).Error()
	if short != "invalid: bad sig" {
		t.Errorf("a short cause changed: %q", short)
	}
	if s := (&Error{Kind: Invalid, Err: errors.New(strings.Repeat("x", maxErrRunes))}).Error(); strings.HasSuffix(s, "…") {
		t.Errorf("a cause of exactly maxErrRunes is cut: %q", s)
	}
	if s := (&Error{Kind: Invalid, Err: errors.New(strings.Repeat("x", maxErrRunes+1))}).Error(); !strings.HasSuffix(s, "…") {
		t.Errorf("a cause over maxErrRunes is not marked as cut: %q", s)
	}
}

func TestVerifyDigestRelease(t *testing.T) {
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	id, err := ReleaseIdentity("v0.54.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := newTestVerifier(srv, loadTrust(t), id).VerifyDigest(context.Background(), fixtureDigest); err != nil {
		t.Fatalf("VerifyDigest = %v, want nil", err)
	}
}

// The same genuine tarball attestation, asked for as another tag, is a valid
// attestation from another signer: an older release cannot pass as a newer one.
func TestVerifyDigestReleaseWrongTag(t *testing.T) {
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	id, err := ReleaseIdentity("v0.54.2")
	if err != nil {
		t.Fatal(err)
	}
	err = newTestVerifier(srv, loadTrust(t), id).VerifyDigest(context.Background(), fixtureDigest)
	if e := kindOf(t, err); e.Kind != WrongSigner {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, WrongSigner)
	}
	if !strings.Contains(err.Error(), fixtureSAN) {
		t.Errorf("error %q does not name the attestation's signer %q", err, fixtureSAN)
	}
}

// A release tarball's attestation does not pass as a box image's.
func TestVerifyDigestBoxIdentityRefusesRelease(t *testing.T) {
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	id, err := BoxImageIdentity()
	if err != nil {
		t.Fatal(err)
	}
	err = newTestVerifier(srv, loadTrust(t), id).VerifyDigest(context.Background(), fixtureDigest)
	if e := kindOf(t, err); e.Kind != WrongSigner {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, WrongSigner)
	}
}

func TestVerifyDigestBadDigest(t *testing.T) {
	srv, hits := serveAttestations(t, listOf(fixtureAttestation(t)))
	id, err := ReleaseIdentity("v0.54.1")
	if err != nil {
		t.Fatal(err)
	}
	v := newTestVerifier(srv, failTrust{t}, id)
	for _, d := range []string{"sha256:xyz", "", fixtureDigest + "0", strings.ToUpper(fixtureDigest), "sha256:" + strings.Repeat("A", 64)} {
		err := v.VerifyDigest(context.Background(), d)
		if e := kindOf(t, err); e.Kind != Unexpected {
			t.Errorf("digest %q: kind = %q (%v), want %q", d, e.Kind, err, Unexpected)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests were sent, want 0", n)
	}
}

func TestReleaseIdentityRejectsBadTag(t *testing.T) {
	for _, tag := range []string{"v0.54", "v0.54.1-rc1", "main", "", "0.54.1", "v01.2.3", "v1.2.3\n", "v1.2.3/../x"} {
		if _, err := ReleaseIdentity(tag); err == nil {
			t.Errorf("ReleaseIdentity(%q) = nil error, want one", tag)
		}
	}
	id, err := ReleaseIdentity("v0.54.1")
	if err != nil {
		t.Fatal(err)
	}
	if got := id.SubjectAlternativeName.SubjectAlternativeName; got != fixtureSAN {
		t.Errorf("SAN = %q, want %q", got, fixtureSAN)
	}
	want, _ := BoxImageIdentity()
	if id.Issuer.Issuer != want.Issuer.Issuer || id.Extensions != want.Extensions {
		t.Errorf("issuer/extensions differ from the box image identity: %+v vs %+v", id, want)
	}
}

func TestNewReleaseNeedsTagAndTimeout(t *testing.T) {
	if _, err := NewRelease(t.TempDir(), 0, "v0.54.1"); err == nil {
		t.Error("NewRelease with a zero timeout = nil error, want one")
	}
	if _, err := NewRelease(t.TempDir(), time.Second, "main"); err == nil {
		t.Error("NewRelease with a bad tag = nil error, want one")
	}
	v, err := NewRelease(t.TempDir(), time.Second, "v0.54.1")
	if err != nil || v == nil {
		t.Fatalf("NewRelease = %v, %v", v, err)
	}
}

// NewRelease installs ReleaseIdentity(tag): with its network pointed at a test server
// and the test trust root, it accepts the fixture for its own tag and only that tag.
func TestNewReleaseInstallsTagIdentity(t *testing.T) {
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	trust := loadTrust(t)
	for _, c := range []struct {
		tag  string
		want Kind // "" is success
	}{{"v0.54.1", ""}, {"v0.54.2", WrongSigner}} {
		v, err := NewRelease(t.TempDir(), time.Second, c.tag)
		if err != nil {
			t.Fatal(err)
		}
		v.Client, v.API, v.Trust = srv.Client(), srv.URL, trust
		err = v.VerifyDigest(context.Background(), fixtureDigest)
		if c.want == "" {
			if err != nil {
				t.Errorf("tag %s: VerifyDigest = %v, want nil", c.tag, err)
			}
			continue
		}
		if e := kindOf(t, err); e.Kind != c.want {
			t.Errorf("tag %s: kind = %q (%v), want %q", c.tag, e.Kind, err, c.want)
		}
	}
}
