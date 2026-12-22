package library

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// CuliBox cannot sign gcloud in yet, and until it can, nothing it says or does
// points a user at a file with a long-lived key. So no source file and no doc
// names the ways to give gcloud one.
func TestNoKeyFilePathAnywhere(t *testing.T) {
	words := []string{
		"google_application_credentials",
		"cloudsdk_auth_credential_file_override",
		"activate-service-account",
		"--key-file",
		"key-file",
		"service account key",
	}
	// The files that may hold them: this list.
	allowed := []string{"internal/library/nokeyfile_test.go"}
	// Working notes, which are not part of the repository.
	notes := []string{"docs/handover", "docs/superpowers"}

	repo := os.DirFS("../..")
	read := map[string]bool{}
	for _, top := range []string{".github", "cmd", "docker", "docs", "internal", "scripts"} {
		err := fs.WalkDir(repo, top, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if slices.Contains(notes, name) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || slices.Contains(allowed, name) {
				return nil
			}
			b, err := fs.ReadFile(repo, name)
			if err != nil {
				return err
			}
			// A binary is no source file.
			if bytes.IndexByte(b, 0) >= 0 {
				return nil
			}
			read[path.Ext(name)] = true
			for i, line := range strings.Split(strings.ToLower(string(b)), "\n") {
				for _, w := range words {
					if strings.Contains(line, w) {
						t.Errorf("%s:%d holds %q", name, i+1, w)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A walk that finds nothing would pass.
	for _, ext := range []string{".go", ".js", ".css", ".md"} {
		if !read[ext] {
			t.Errorf("no %s file was read", ext)
		}
	}
}
