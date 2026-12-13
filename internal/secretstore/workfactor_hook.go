package secretstore

import "testing"

// SetWorkFactorForTest lowers the scrypt work factor of every passphrase wrap made
// afterwards (n is age's log2 N, 1 to 30; 0 restores age's default). Tests in
// other packages call it once, in TestMain, so the real store runs fast. It panics
// in any binary that is not a go test binary (testing.Testing), so a release build
// cannot weaken a store: the call is the whole guard, and there is no flag or
// environment switch. Not safe for concurrent use with a running store.
func SetWorkFactorForTest(n int) {
	if !testing.Testing() {
		panic("secretstore: SetWorkFactorForTest called outside a test binary")
	}
	if n < 0 || n > 30 {
		panic("secretstore: work factor out of range")
	}
	scryptWorkFactor = n
}
