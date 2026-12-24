package unattended

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func newCA(t *testing.T) *CA {
	t.Helper()
	ca, err := NewCA(t0)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func newLeaf(t *testing.T, ca *CA, app string, now time.Time) Leaf {
	t.Helper()
	l, err := ca.Leaf(app, now)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNewCAIsAnAnchorAWSAccepts(t *testing.T) {
	ca := newCA(t)
	block, rest := pem.Decode([]byte(ca.CertPEM()))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("CertPEM is not exactly one certificate: %q", ca.CertPEM())
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pub, ok := c.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Errorf("public key is %T, want P-256", c.PublicKey)
	}
	if !c.BasicConstraintsValid || !c.IsCA || c.KeyUsage != x509.KeyUsageCertSign {
		t.Errorf("CA:%v (valid %v), usage %v; want CA:true and keyCertSign only", c.IsCA, c.BasicConstraintsValid, c.KeyUsage)
	}
	if c.SignatureAlgorithm != x509.ECDSAWithSHA256 || c.Version != 3 {
		t.Errorf("signed with %v, version %d", c.SignatureAlgorithm, c.Version)
	}
	if want := t0.AddDate(2, 0, 0); !ca.NotAfter().Equal(want) || !c.NotAfter.Equal(want) {
		t.Errorf("ends %v, want %v", ca.NotAfter(), want)
	}
}

func TestLeaf(t *testing.T) {
	ca := newCA(t)
	l := newLeaf(t, ca, "1cost", t0)
	c := l.cert
	if c.Subject.CommonName != "culibox-app-1cost" {
		t.Errorf("CN = %q", c.Subject.CommonName)
	}
	if !c.NotBefore.Equal(t0.Add(-5*time.Minute)) || !c.NotAfter.Equal(t0.Add(time.Hour)) {
		t.Errorf("valid %v to %v", c.NotBefore, c.NotAfter)
	}
	if c.IsCA || !c.BasicConstraintsValid || c.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("CA:%v, usage %v; want CA:false and digitalSignature only", c.IsCA, c.KeyUsage)
	}
	if err := c.CheckSignatureFrom(ca.cert); err != nil {
		t.Errorf("not signed by the CA: %v", err)
	}
	if len(l.Serial()) != 32 || l.Serial() != c.SerialNumber.Text(16) {
		t.Errorf("Serial() = %q, certificate has %s", l.Serial(), c.SerialNumber.Text(16))
	}
	other := newLeaf(t, ca, "1cost", t0)
	if other.key.Equal(l.key) || other.Serial() == l.Serial() {
		t.Error("two leaves share a key or a serial number")
	}
}

func TestLeafRefuses(t *testing.T) {
	ca := newCA(t)
	for _, app := range []string{"", "Upper", "a/b", "a b", "-a", "a\nb", "culibox,CN=x", strings.Repeat("a", 64)} {
		if _, err := ca.Leaf(app, t0); err == nil {
			t.Errorf("app name %q was accepted", app)
		}
	}
	for _, now := range []time.Time{ca.NotAfter().Add(time.Second), t0.Add(-time.Hour)} {
		if _, err := ca.Leaf("demo", now); err == nil {
			t.Errorf("a leaf was made at %v, outside the CA's dates", now)
		}
	}
}
