package bundle

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func stubReach(rawURL string) ReachVerdict {
	switch {
	case strings.Contains(rawURL, "//no."):
		return ReachVerdict{Host: "no.example.com", Port: 443, Code: "not_allowed", Allowable: true}
	case strings.Contains(rawURL, "//p."):
		return ReachVerdict{Host: "p.example.org", Port: 80, Code: "http"}
	}
	return ReachVerdict{}
}

func leaveOutServers() map[string]any {
	return map[string]any{
		"a": map[string]any{"url": "https://ok.example.com/x"},
		"b": map[string]any{"url": "https://no.example.com/mcp?token=S3CRET"},
		"c": map[string]any{"command": "x"},
		"d": map[string]any{"type": "http", "url": "http://p.example.org/"},
	}
}

func TestLeaveOutSplitsByReach(t *testing.T) {
	in := leaveOutServers()
	kept, left := LeaveOut(in, stubReach)
	names := []string{}
	for n := range kept {
		names = append(names, n)
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"a", "c"}) {
		t.Fatalf("kept = %v", names)
	}
	want := []Drop{
		{Kind: "mcp", Name: "b", Reason: "no.example.com is not allowed", Host: "no.example.com", Port: 443, Code: "not_allowed", Allowable: true},
		{Kind: "mcp", Name: "d", Reason: "uses http; a box connects over https only", Host: "p.example.org", Port: 80, Code: "http"},
	}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left = %+v\nwant   %+v", left, want)
	}
	if len(in) != 4 {
		t.Fatalf("input mutated: %d servers", len(in))
	}
}

func TestLeaveOutReasons(t *testing.T) {
	cases := []struct {
		v    ReachVerdict
		want string
	}{
		{ReachVerdict{Host: "h.example.com", Port: 8443, Code: "port"}, "h.example.com uses port 8443; a box connects on port 443 only"},
		{ReachVerdict{Host: "10.0.0.5", Port: 443, Code: "local"}, "10.0.0.5 is a local or IP address; a box cannot reach it"},
		{ReachVerdict{Code: "bad_url"}, "its url is not valid"},
	}
	for _, c := range cases {
		v := c.v
		_, left := LeaveOut(map[string]any{"s": map[string]any{"url": "https://x/"}}, func(string) ReachVerdict { return v })
		if len(left) != 1 || left[0].Reason != c.want || left[0].Code != c.v.Code {
			t.Errorf("%s: left = %+v, want reason %q", c.v.Code, left, c.want)
		}
	}
}

func TestLeaveOutNeverCarriesTheURL(t *testing.T) {
	_, left := LeaveOut(leaveOutServers(), stubReach)
	b, err := json.Marshal(left)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"S3CRET", "/mcp", "://"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("%q in %s", bad, b)
		}
	}
}

func TestLeaveOutNilReachKeepsAll(t *testing.T) {
	kept, left := LeaveOut(leaveOutServers(), nil)
	if len(kept) != 4 || len(left) != 0 {
		t.Fatalf("kept %d left %+v", len(kept), left)
	}
}

// filterMCPSource keeps servers as the named mcpServer type; LeaveOut must see
// their url all the same.
func TestLeaveOutSeesNamedServerType(t *testing.T) {
	in := map[string]any{"b": mcpServer{"url": "https://no.example.com/"}}
	kept, left := LeaveOut(in, stubReach)
	if len(kept) != 0 || len(left) != 1 || left[0].Name != "b" {
		t.Fatalf("kept %v left %+v", kept, left)
	}
}

// Rows W30a to W30e of the slice's Words table, after "<name>, dash,". The page
// words four of them by the code (internal/web checks that the two agree); the
// session's rail and the row of a folder CuliBox cannot use show Reason as it is.
func TestFolderDropWords(t *testing.T) {
	for code, want := range map[string]string{
		"folder_gone":       "its folder is not on this machine",
		"folder_writable":   "a box can change its folder",
		"folder_not_shared": "its folder is not shared with the box VM",
		"folder_unsafe":     "CuliBox cannot use its folder: it is your home folder",
		"folder_overlap":    "this project can already read its folder",
	} {
		if d, want := FolderDrop("ops", code, "it is your home folder"), (Drop{Kind: "folder", Name: "ops", Entry: "ops", Code: code, Reason: want}); d != want {
			t.Errorf("FolderDrop(%s) = %+v, want %+v", code, d, want)
		}
	}
}

func TestToolDropWords(t *testing.T) {
	for code, want := range map[string]string{
		"tool_missing": "not installed yet", "tool_failed": "install failed", "tool_arch": "not available for this computer's processor",
		"tool_gone": "its tool eksctl is no longer in your Library; add it again, or remove this server",
	} {
		if got := ToolDrop("eksctl", code); got != (Drop{Kind: "tool", Name: "eksctl", Entry: "eksctl", Code: code, Reason: want}) {
			t.Errorf("%s: %+v", code, got)
		}
	}
	if got := ToolShadowDrop("folder", "ops", "helm"); got != (Drop{Kind: "folder", Name: "ops", Entry: "ops", Code: "tool_shadow", Reason: "the box's own helm is used"}) {
		t.Errorf("shadow: %+v", got)
	}
	if got := ToolOtherDrop("folder", "ops", "helm", "kctx"); got != (Drop{Kind: "folder", Name: "ops", Entry: "ops", Code: "tool_shadow", Reason: "helm from kctx is used"}) {
		t.Errorf("another entry's: %+v", got)
	}
	if got := ToolCapDrop("tool", "z", 32); got != (Drop{Kind: "tool", Name: "z", Entry: "z", Code: "tool_cap", Reason: "a box can take at most 32 tool folders"}) {
		t.Errorf("cap: %+v", got)
	}
}
