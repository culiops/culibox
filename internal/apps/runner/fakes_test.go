package runner

import (
	"fmt"
	"io/fs"
	"os"
)

// fakeOut stands in for the runner's safe reader of a step's out/ folder.
type fakeOut struct {
	files map[string][]byte
	errs  map[string]error // a name that fails to read (or to stat) with this error
}

func (f fakeOut) Has(name string) (bool, error) {
	if err := f.errs[name]; err != nil {
		return false, err
	}
	_, ok := f.files[name]
	return ok, nil
}

func (f fakeOut) Read(name string, max int64) ([]byte, error) {
	if err := f.errs[name]; err != nil {
		return nil, err
	}
	b, ok := f.files[name]
	if !ok {
		return nil, fmt.Errorf("read %s: %w", name, fs.ErrNotExist)
	}
	if int64(len(b)) > max {
		return nil, ErrOutputTooLarge
	}
	return b, nil
}

func mustRead(t interface {
	Helper()
	Fatal(...any)
}, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
