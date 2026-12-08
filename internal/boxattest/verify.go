// Package boxattest checks that a published box image was built by culibox's
// box-image workflow on main, using the build provenance GitHub stores for its
// digest. A failed check is an *Error, and the caller refuses the image.
//
// It verifies with github.com/sigstore/sigstore-go v1.3.0 (Apache-2.0). Dependency
// record: sigstore-go v1.3.0 (Apache-2.0) adds 67 modules to the culibox binary (51
// Apache-2.0, 8 MIT, 8 BSD, 0 copyleft); +24.3 MB (46,844,668 to 71,127,274 bytes,
// go build -trimpath, go1.26.11 linux/amd64, measured at 3e129d48 and at the commit
// that added this line; the second figure includes this package's own code). The
// repo ships no third-party NOTICE files today.
package boxattest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"

	boximage "github.com/culiops/culibox/docker/culibox"
)

// The verify policy. A published box image passes when one of the attestations
// GitHub holds for its index digest is build provenance, signed through Fulcio by
// this workflow at this ref, for this repository, on a GitHub-hosted runner.
const (
	// SignerWorkflow is the certificate's SAN: the workflow file and ref that signed.
	SignerWorkflow = "https://github.com/culiops/culibox/.github/workflows/box-image.yml@refs/heads/main"
	// OIDCIssuer issued the identity token Fulcio certified: GitHub Actions.
	OIDCIssuer = "https://token.actions.githubusercontent.com"
	// SourceRepo is the repository the run built (extension 1.3.6.1.4.1.57264.1.12).
	SourceRepo = "https://github.com/culiops/culibox"
	// SourceRepoID is culiops/culibox's numeric repository ID (extension
	// 1.3.6.1.4.1.57264.1.15), so a repository that later takes the name does not
	// pass. Measured 2026-12-05: `gh api repos/culiops/culibox` gives id 1422895906;
	// the real release.yml certificate in testdata carries the same value.
	SourceRepoID = "1422895906"
	// SourceOwnerID is the culiops owner's numeric ID (extension 1.3.6.1.4.1.57264.1.17),
	// from the same call (owner.id 122222195) and the same certificate.
	SourceOwnerID = "122222195"
	// RunnerHosted is the runner environment (extension 1.3.6.1.4.1.57264.1.11) of a
	// runner GitHub hosts.
	RunnerHosted = "github-hosted"
	// PredicateProvenance is the in-toto predicate type of SLSA build provenance.
	PredicateProvenance = "https://slsa.dev/provenance/v1"
)

// errNotProvenance: an attestation verified and the expected identity signed it,
// but it is not build provenance (an SBOM, say).
var errNotProvenance = errors.New("the attestation is not build provenance")

// TrustSource gives the Sigstore trust root (Fulcio, Rekor and CT log keys) to
// verify against.
type TrustSource interface {
	TrustedMaterial(ctx context.Context) (root.TrustedMaterial, error)
}

// Verifier checks the build provenance of published box image digests. Its identity
// and options are set only inside this package; a Verifier without them refuses
// every digest.
type Verifier struct {
	Client *http.Client // asks the attestations API; never http.DefaultClient
	API    string       // the attestations API base URL (DefaultAPI)
	Trust  TrustSource

	identity verify.CertificateIdentity
	options  []verify.VerifierOption
}

// releaseSANPrefix and the tag make a release tarball's certificate SAN: the
// release workflow at the tag it ran for.
const releaseSANPrefix = "https://github.com/culiops/culibox/.github/workflows/release.yml@refs/tags/"

// releaseTagRE is a release tag: v, then three numbers without leading zeros. It
// repeats selfupgrade.ValidTag's expression because this package does not import
// selfupgrade; a SAN is built from a tag only after it matches.
var releaseTagRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// BoxImageIdentity is the signer a box image's provenance must come from: SAN
// SignerWorkflow and issuer OIDCIssuer, both exact, with the extensions SourceRepo,
// SourceRepoID, SourceOwnerID and RunnerHosted. sigstore-go's CompareExtensions
// compares every field set here against the certificate's, so a missing one fails.
func BoxImageIdentity() (verify.CertificateIdentity, error) {
	return identityFor(SignerWorkflow)
}

// ReleaseIdentity is the signer a release tarball's provenance must come from: the
// box image identity with the SAN
// https://github.com/culiops/culibox/.github/workflows/release.yml@refs/tags/<tag>,
// exact. The tag in the SAN ties the bytes to that version, so an older genuine
// tarball cannot pass as a newer one. A tag that is not vMAJOR.MINOR.PATCH is an error.
func ReleaseIdentity(tag string) (verify.CertificateIdentity, error) {
	if !releaseTagRE.MatchString(tag) {
		return verify.CertificateIdentity{}, errors.New("the release tag is not vMAJOR.MINOR.PATCH")
	}
	return identityFor(releaseSANPrefix + tag)
}

// identityFor is the identity of a certificate with the exact SAN san and everything
// else the same for every culibox signer.
func identityFor(sanValue string) (verify.CertificateIdentity, error) {
	san, err := verify.NewSANMatcher(sanValue, "")
	if err != nil {
		return verify.CertificateIdentity{}, err
	}
	issuer, err := verify.NewIssuerMatcher(OIDCIssuer, "")
	if err != nil {
		return verify.CertificateIdentity{}, err
	}
	return verify.NewCertificateIdentity(san, issuer, certificate.Extensions{
		SourceRepositoryURI: SourceRepo,
		RunnerEnvironment:   RunnerHosted,

		SourceRepositoryIdentifier:      SourceRepoID,
		SourceRepositoryOwnerIdentifier: SourceOwnerID,
	})
}

// productionOptions are gh attestation verify's options for Sigstore's public-good
// instance (cli/cli pkg/cmd/attestation/verification/sigstore.go,
// newPublicGoodVerifierWithTrustedRoot): the certificate carries an SCT from a
// trusted CT log, the signature has an entry in a trusted Rekor log, and that entry's
// time is the signing time the certificate is checked at.
func productionOptions() []verify.VerifierOption {
	return []verify.VerifierOption{
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1),
	}
}

// Verify returns nil when GitHub holds, for ref's digest, an attestation that
// verifies against Trust's root and is build provenance from v's identity. One such
// attestation is enough. Otherwise it returns an *Error: Unexpected, with no request
// sent, for a ref that is not boximage.ValidPublished; the fetch's error; the trust
// root's error; or, when no attestation passes, pickKind's.
func (v *Verifier) Verify(ctx context.Context, ref string) error {
	if !boximage.ValidPublished(ref) {
		return &Error{Kind: Unexpected, Err: errors.New("the image is not " + boximage.PublishedRepo + "@sha256:<64 hex>")}
	}
	return v.VerifyDigest(ctx, strings.TrimPrefix(ref, boximage.PublishedRepo+"@"))
}

// VerifyDigest is Verify for a bare digest, "sha256:<64 hex>": nil when GitHub holds
// an attestation of it that verifies against Trust's root and is build provenance
// from v's identity. With NewRelease's Verifier the digest is a release tarball's.
// A digest of any other shape is Unexpected, with no request sent.
func (v *Verifier) VerifyDigest(ctx context.Context, digest string) error {
	if v.Client == nil || v.Trust == nil || len(v.options) == 0 || !hasIdentity(v.identity) {
		return &Error{Kind: Unexpected, Err: errors.New("the provenance verifier is not set up")}
	}
	if !digestRE.MatchString(digest) {
		return &Error{Kind: Unexpected, Err: errors.New("the digest is not sha256:<64 hex>")}
	}
	sum, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	if err != nil {
		return &Error{Kind: Unexpected, Err: errors.New("the digest is not hex")}
	}
	raw, err := fetchBundles(ctx, v.Client, v.API, digest)
	if err != nil {
		return err
	}
	tm, err := v.Trust.TrustedMaterial(ctx)
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return e
		}
		return &Error{Kind: Unexpected, Err: fmt.Errorf("the Sigstore trust root is not available: %q", err.Error())}
	}
	sv, err := verify.NewVerifier(tm, v.options...)
	if err != nil {
		return &Error{Kind: Unexpected, Err: fmt.Errorf("the Sigstore verifier did not start: %q", err.Error())}
	}
	return firstPass(raw, func(b *bundle.Bundle) error { return checkEntity(sv, b, sum, v.identity) })
}

// firstPass parses each raw bundle and checks it: nil as soon as one check returns
// nil, else pickKind of the failures. A bundle that does not parse is Invalid and is
// not checked.
func firstPass(raw []json.RawMessage, check func(*bundle.Bundle) error) error {
	var errs []error
	for _, r := range raw {
		var b bundle.Bundle
		if err := b.UnmarshalJSON(r); err != nil {
			errs = append(errs, &Error{Kind: Invalid, Err: fmt.Errorf("an attestation is not a Sigstore bundle: %q", err.Error())})
			continue
		}
		err := check(&b)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
	}
	return pickKind(errs)
}

// hasIdentity reports whether id names a signer: sigstore-go refuses an identity
// without SAN or issuer criteria only when the check runs, which would read as
// WrongSigner.
func hasIdentity(id verify.CertificateIdentity) bool {
	san := id.SubjectAlternativeName.SubjectAlternativeName != "" || id.SubjectAlternativeName.Regexp.String() != ""
	issuer := id.Issuer.Issuer != "" || id.Issuer.Regexp.String() != ""
	return san && issuer
}

// checkEntity verifies e with sv against the sha256 digest and the identity id. It
// returns nil for build provenance signed by id; errNotProvenance for any other
// statement signed by id; a WrongSigner *Error when e verifies but its certificate
// does not match id; and an Invalid *Error for any other failure. sigstore-go checks
// the log entry, the timestamps, the certificate chain, the SCT, the signature and
// the digest before the identity (verify.Verifier.Verify), so WrongSigner means a
// valid attestation from someone else.
func checkEntity(sv *verify.Verifier, e verify.SignedEntity, digest []byte, id verify.CertificateIdentity) error {
	res, err := sv.Verify(e, verify.NewPolicy(verify.WithArtifactDigest("sha256", digest), verify.WithCertificateIdentity(id)))
	if err != nil {
		var noMatch *verify.ErrNoMatchingCertificateIdentity
		if errors.As(err, &noMatch) {
			return &Error{Kind: WrongSigner, Err: signerError(e, noMatch, id)}
		}
		return &Error{Kind: Invalid, Err: fmt.Errorf("an attestation does not verify: %q", err.Error())}
	}
	if res == nil || res.Statement == nil || res.Statement.GetPredicateType() != PredicateProvenance {
		return errNotProvenance
	}
	return nil
}

// signerError says who signed instead: the certificate's SAN when it differs from
// id's, else sigstore-go's reason (the issuer or an extension differs). Both come
// from the certificate, so both are quoted.
func signerError(e verify.SignedEntity, noMatch *verify.ErrNoMatchingCertificateIdentity, id verify.CertificateIdentity) error {
	if vc, err := e.VerificationContent(); err == nil {
		if cert := vc.Certificate(); cert != nil {
			s, err := certificate.SummarizeCertificate(cert)
			if err == nil && s.SubjectAlternativeName != id.SubjectAlternativeName.SubjectAlternativeName {
				return fmt.Errorf("an attestation is signed by %q", s.SubjectAlternativeName)
			}
		}
	}
	reason := noMatch.Error()
	if errs := noMatch.Unwrap(); len(errs) > 0 {
		reason = errs[len(errs)-1].Error()
	}
	return fmt.Errorf("an attestation's signer does not match: %q", reason)
}

// pickKind is the error for a digest none of whose attestations passed, from their
// errors: WrongSigner when one verified but another identity signed it (a real
// attestation, not ours), else Invalid when one did not verify, else NoAttestation
// (each was the expected signer's, but none is build provenance). It keeps the first
// cause of the kind it returns. An error it does not know counts as Invalid.
func pickKind(errs []error) *Error {
	var wrong, invalid *Error
	for _, err := range errs {
		if errors.Is(err, errNotProvenance) {
			continue
		}
		var e *Error
		if !errors.As(err, &e) || e.Kind != WrongSigner && e.Kind != Invalid {
			e = &Error{Kind: Invalid, Err: errors.New("an attestation could not be checked")}
		}
		switch {
		case e.Kind == WrongSigner && wrong == nil:
			wrong = e
		case e.Kind == Invalid && invalid == nil:
			invalid = e
		}
	}
	switch {
	case wrong != nil:
		return wrong
	case invalid != nil:
		return invalid
	}
	return &Error{Kind: NoAttestation, Err: errors.New("no attestation of this digest is build provenance")}
}
