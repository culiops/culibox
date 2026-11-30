package main

import (
	"fmt"
	"io"

	"github.com/culiops/culibox/internal/boxvm"
)

// boxSetupColimaFloor checks colima version v against boxvm.MinColima before
// box setup touches the VM (#368). Below it: a FAIL line and false (older
// colima adds its cache folder to the VM, so every boxed spawn would be
// refused). Unreadable: a WARN line and true, since a colima that cannot say
// its version may still be new enough and setup's own checks still run.
// setUp adds the recreate step: an upgraded colima may not start a VM an
// older one made.
func boxSetupColimaFloor(v string, setUp bool, w io.Writer) bool {
	ok, known := boxvm.ColimaFloor(v)
	switch {
	case !known:
		fmt.Fprintf(w, "WARN colima: cannot read its version (%q); CuliBox needs colima %s or newer\n", v, boxvm.MinColima)
		return true
	case !ok:
		next := "culibox box setup"
		if setUp {
			next = "culibox box setup -recreate"
		}
		fmt.Fprintf(w, "FAIL colima %s is older than %s, which CuliBox needs (older colima adds its cache folder to the box VM, so every boxed spawn is refused). Run `brew upgrade colima`, then `%s`.\n", v, boxvm.MinColima, next)
		return false
	}
	return true
}
