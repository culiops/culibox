package clone

// CopyKey is the name this package keeps a directory's records under: the value
// an entry of the deleted list holds in Gone for a copy. It is exported for the
// page's "Bring it back", which must not pick a copy that no longer has the
// work.
func CopyKey(dir string) (string, error) { return cloneKeyHash(dir) }
