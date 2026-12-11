package library

import (
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// config cannot import this package (config is lower in the import graph), so
// it keeps its own copy of the entry-name rule. This pins the two together.
func TestNamePatternsAgree(t *testing.T) {
	if config.LibraryNamePattern != NamePattern {
		t.Fatalf("config.LibraryNamePattern = %q, library.NamePattern = %q", config.LibraryNamePattern, NamePattern)
	}
}
