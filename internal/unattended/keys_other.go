//go:build !darwin

package unattended

// NewKeys keeps the keys of this data folder in files.
func NewKeys(dataDir string) Keys { return NewFileKeys(dataDir) }
