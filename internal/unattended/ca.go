// Package unattended lets an app's steps reach AWS when nobody is signed in:
// CuliBox keeps a small certificate authority of its own, makes a certificate
// in memory for each step, and trades it at AWS IAM Roles Anywhere for a
// session of 15 minutes. Nothing here falls back to another way of signing in.
package unattended

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"time"
)

const (
	caYears    = 2
	leafLife   = time.Hour
	leafBefore = 5 * time.Minute // AWS's clock may be behind this one
	cnPrefix   = "culibox-app-"

	certBlock = "CERTIFICATE"
	keyBlock  = "PRIVATE KEY"
)

// appRE is the rule for an app's name (manifest.NamePattern). The name becomes
// the certificate's, which the role in AWS compares, so nothing else gets in.
var appRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// CA is CuliBox's own certificate authority: what AWS trusts is its
// certificate, what signs for an app is its key. Printing one never shows the
// key.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewCA makes an authority with a new key, valid for two years from now.
func NewCA(now time.Time) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	cert, err := issue(&x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "CuliBox app runs"},
		NotBefore:             now.Add(-leafBefore),
		NotAfter:              now.AddDate(caYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}, nil, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &CA{cert: cert, key: key}, nil
}

// issue signs tpl with key; parent nil means it signs itself.
func issue(tpl, parent *x509.Certificate, pub *ecdsa.PublicKey, key *ecdsa.PrivateKey) (*x509.Certificate, error) {
	if parent == nil {
		parent = tpl
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, pub, key)
	if err != nil {
		return nil, fmt.Errorf("make the certificate: %w", err)
	}
	return x509.ParseCertificate(der)
}

// newSerial is a random serial number that always has 32 hex digits. AWS names
// the session after it, and with no leading zero there is one way to write it.
func newSerial() (*big.Int, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("make a serial number: %w", err)
	}
	b[0] = b[0]&0x3f | 0x40
	return new(big.Int).SetBytes(b), nil
}

// CertPEM is the public certificate, the one AWS is given as trust anchor.
func (c *CA) CertPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: certBlock, Bytes: c.cert.Raw}))
}

// NotAfter is when AWS stops accepting anything this authority signed.
func (c *CA) NotAfter() time.Time { return c.cert.NotAfter }

// Leaf makes a certificate for one app, with a new key that stays in memory.
func (c *CA) Leaf(app string, now time.Time) (Leaf, error) {
	if !appRE.MatchString(app) {
		return Leaf{}, fmt.Errorf("%q is not an app name", app)
	}
	if now.After(c.cert.NotAfter) {
		return Leaf{}, fmt.Errorf("CuliBox's certificate ended on %s; set up running without a sign-in again", c.cert.NotAfter.Format("2006-01-02"))
	}
	if now.Before(c.cert.NotBefore) {
		return Leaf{}, fmt.Errorf("CuliBox's certificate starts on %s, which is in the future; check this computer's clock", c.cert.NotBefore.Format("2006-01-02 15:04"))
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Leaf{}, fmt.Errorf("make the key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return Leaf{}, err
	}
	cert, err := issue(&x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cnPrefix + app},
		NotBefore:             now.Add(-leafBefore),
		NotAfter:              now.Add(leafLife),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true, // written out as CA:false
	}, c.cert, &key.PublicKey, c.key)
	if err != nil {
		return Leaf{}, err
	}
	return Leaf{cert: cert, key: key}, nil
}

// String names the authority by its public parts.
func (c CA) String() string {
	if c.cert == nil {
		return "CuliBox CA (empty)"
	}
	return fmt.Sprintf("CuliBox CA %s, until %s", hex.EncodeToString(c.cert.SerialNumber.Bytes()), c.cert.NotAfter.Format("2006-01-02"))
}

// Format makes every fmt verb print String: %#v and %d would otherwise spell
// out the fields.
func (c CA) Format(f fmt.State, _ rune) { io.WriteString(f, c.String()) }

// marshal is the certificate and the key as PEM, for the key file.
func (c *CA) marshal() ([]byte, error) {
	der, err := c.keyDER()
	if err != nil {
		return nil, err
	}
	return append([]byte(c.CertPEM()), pem.EncodeToMemory(&pem.Block{Type: keyBlock, Bytes: der})...), nil
}

func (c *CA) keyDER() ([]byte, error) {
	if c == nil || c.cert == nil || c.key == nil {
		return nil, errors.New("there is no key to keep")
	}
	der, err := x509.MarshalPKCS8PrivateKey(c.key)
	if err != nil {
		return nil, errors.New("the key cannot be written")
	}
	return der, nil
}

func parseCAPEM(b []byte) (*CA, error) {
	cert, rest := pem.Decode(b)
	if cert == nil || cert.Type != certBlock {
		return nil, errors.New("the key file is malformed")
	}
	key, rest := pem.Decode(rest)
	if key == nil || key.Type != keyBlock || len(rest) != 0 {
		return nil, errors.New("the key file is malformed")
	}
	return parseCA(cert.Bytes, key.Bytes)
}

// parseCA puts a kept authority together again. Its errors are fixed texts: a
// parser's own could repeat a piece of the key.
func parseCA(certDER, keyDER []byte) (*CA, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, errors.New("the kept certificate is malformed")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyDER)
	if err != nil {
		return nil, errors.New("the kept key is malformed")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() || !key.PublicKey.Equal(cert.PublicKey) || !cert.IsCA {
		return nil, errors.New("the kept key and certificate do not belong together")
	}
	return &CA{cert: cert, key: key}, nil
}

// Leaf is one app's certificate and its key, made for one step and never
// written anywhere.
type Leaf struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// Serial is the certificate's serial number in lower-case hex: the name of the
// session in CloudTrail.
func (l Leaf) Serial() string {
	if l.cert == nil {
		return ""
	}
	return hex.EncodeToString(l.cert.SerialNumber.Bytes())
}

// String names the certificate without its key.
func (l Leaf) String() string {
	if l.cert == nil {
		return "certificate (empty)"
	}
	return fmt.Sprintf("certificate %s for %s", l.Serial(), l.cert.Subject.CommonName)
}

// Format makes every fmt verb print String.
func (l Leaf) Format(f fmt.State, _ rune) { io.WriteString(f, l.String()) }
