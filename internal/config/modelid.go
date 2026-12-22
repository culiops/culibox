package config

import "regexp"

// modelIDRE is what a typed model id may look like. It cannot start with a
// dash, so it is never read as a flag after --model, and it holds no space,
// quote, slash or shell character. The apps manifest keeps its own copy of the
// same shape (internal/apps/manifest ValidModel); config cannot import it, and
// TestModelShapeMatchesConfig keeps the two equal.
var modelIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.\[\]-]{0,63}$`)

// ValidModelID reports whether s has the shape of a model id.
func ValidModelID(s string) bool { return modelIDRE.MatchString(s) }
