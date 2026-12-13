// Command workfactorprobe is built (not run by go test ./...: testdata is skipped)
// by TestWorkFactorHookRefusesOutsideATestBinary. It is a plain binary, so the hook
// must panic. If it returns, the program prints "hook accepted" and exits 0.
package main

import (
	"fmt"

	"github.com/culiops/culibox/internal/secretstore"
)

func main() {
	secretstore.SetWorkFactorForTest(10)
	fmt.Println("hook accepted")
}
