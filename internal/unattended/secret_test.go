package unattended

import (
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"testing"
)

func noKey(t *testing.T, where, text string, key *ecdsa.PrivateKey) {
	t.Helper()
	d, err := key.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	list := strings.Trim(fmt.Sprint(d), "[]")
	for form, s := range map[string]string{
		"hex": hex.EncodeToString(d), "decimal": new(big.Int).SetBytes(d).String(),
		"base64": base64.StdEncoding.EncodeToString(d), "bytes": list, "bytes with commas": strings.ReplaceAll(list, " ", ", "),
		"PEM": "PRIVATE KEY",
	} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
			t.Errorf("%s holds a private key (%s)", where, form)
		}
	}
}

func noJSONSecret(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		return // a type that cannot be written as JSON cannot leak through it
	}
	if s := string(b); strings.Contains(s, "the-secret-part") || strings.Contains(s, "the-token-part") {
		t.Errorf("%T as JSON holds a credential", v)
	}
}
