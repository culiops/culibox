// Package culibox carries the user guides embedded in the binary, so the
// managed Desk guides folder can be written without the source tree.
package culibox

import (
	"embed"
	"io/fs"
)

//go:embed README.md docs/*.md docs/images/*
var guides embed.FS

// Guides returns the embedded user docs. README.md, docs/<NAME>.md and
// docs/images/<file> are its paths.
func Guides() fs.FS { return guides }
