package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestValidToolPathEntry(t *testing.T) {
	for _, p := range []string{"/a", "/srv/my tools", "/opt/culibox-tools/kctx/v1/bin", "/a/..b/.c", "/" + strings.Repeat("a", maxToolPathEntryLen-1)} {
		if err := ValidToolPathEntry(p); err != nil {
			t.Errorf("ValidToolPathEntry(%.40q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{
		"", ".", "a", "relative/x", "./a", "/", "/a/", "/a//b", "//a", "/a/./b", "/a/../b", "/a/.", "/a/..",
		"/a:/b", "/a\nb", "/a\x00b", "/a\x7fb", "/a\u0085b", "/a\xffb", "/" + strings.Repeat("a", maxToolPathEntryLen),
	} {
		if err := ValidToolPathEntry(p); err == nil {
			t.Errorf("ValidToolPathEntry(%.40q) = nil, want a refusal", p)
		}
	}
}

func TestToolPathEnvValue(t *testing.T) {
	if v, err := ToolPathEnvValue(nil); v != "" || err != nil {
		t.Fatalf("no folders = %q, %v", v, err)
	}
	// The order is the caller's: the first folder wins a name.
	if v, err := ToolPathEnvValue([]string{"/b", "/a"}); v != "/b:/a" || err != nil {
		t.Fatalf("two folders = %q, %v", v, err)
	}
	if v, err := ToolPathEnvValue([]string{"/a", "/b:/c"}); err == nil || v != "" {
		t.Fatalf("an invalid entry gave %q, %v; want a refusal", v, err)
	}
	var dirs []string
	for i := range MaxToolPathEntries {
		dirs = append(dirs, fmt.Sprintf("/e%d", i))
	}
	if v, err := ToolPathEnvValue(dirs); err != nil || strings.Count(v, ":") != MaxToolPathEntries-1 {
		t.Fatalf("%d folders = %q, %v", MaxToolPathEntries, v, err)
	}
	if v, err := ToolPathEnvValue(append(dirs, "/more")); err == nil || v != "" {
		t.Fatalf("%d folders gave %q, %v; want a refusal", MaxToolPathEntries+1, v, err)
	}
}

func TestToolsHashOrderFree(t *testing.T) {
	if h := ToolsHash(nil); h != "" {
		t.Fatalf("no folders = %q, want none", h)
	}
	in := []string{"/b", "/a"}
	h := ToolsHash(in)
	if len(h) != 16 || strings.Trim(h, "0123456789abcdef") != "" {
		t.Fatalf("hash %q is not 16 hex characters", h)
	}
	if !slices.Equal(in, []string{"/b", "/a"}) {
		t.Fatalf("the caller's list was reordered: %q", in)
	}
	if h != ToolsHash([]string{"/a", "/b"}) {
		t.Fatal("the order changed the hash")
	}
	if h == ToolsHash([]string{"/a"}) || h == ToolsHash([]string{"/a/b"}) {
		t.Fatal("another set gave the same hash")
	}
}

// box cannot import config (config imports box), so the in-box wrapper holds
// the variable's name and the entry cap as text. This keeps the copies in step.
func TestWrapperNamesToolPathEnv(t *testing.T) {
	src, err := os.ReadFile("../box/argv.go")
	if err != nil {
		t.Fatal(err)
	}
	_, wrap, ok := strings.Cut(string(src), "const inContainerWrap = `")
	if !ok {
		t.Fatal("inContainerWrap not found in internal/box/argv.go")
	}
	wrap, _, _ = strings.Cut(wrap, "`")
	for _, want := range []string{
		"${" + ToolPathEnv + "-}",
		"in $" + ToolPathEnv + ";",
		"-lt " + strconv.Itoa(MaxToolPathEntries) + " ]",
	} {
		if !strings.Contains(wrap, want) {
			t.Errorf("the wrapper does not hold %q:\n%s", want, wrap)
		}
	}
}
