package skillruns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/memhome"
)

// Made-up ids of sessions and conversations folders.
const (
	sidA = "11111111-aaaa-4aaa-8aaa-111111111111"
	sidB = "22222222-bbbb-4bbb-8bbb-222222222222"
	sidC = "33333333-cccc-4ccc-8ccc-333333333333"
	keyA = "0a0a0a0a0a0a"
	keyB = "0b0b0b0b0b0b"
)

// world is a made-up machine: a home, CuliBox's data folder and a project.
type world struct {
	t                *testing.T
	root, home, data string
	proj             string
	c                Collector
	now              time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, root: root, home: filepath.Join(root, "home", "u"), data: filepath.Join(root, "data"), now: time.Now()}
	w.proj = filepath.Join(w.home, "proj")
	for _, d := range []string{w.proj, w.data} {
		w.mkdir(d)
	}
	w.c = Collector{Home: w.home, DataDir: w.data}
	return w
}

func (w *world) project() Project {
	return Project{Name: "proj", Folder: w.proj, InPlace: true, BoxKeys: []string{keyA}}
}

func (w *world) mkdir(dir string) {
	w.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) write(path, content string) string {
	w.t.Helper()
	w.mkdir(filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (w *world) link(target, path string) {
	w.t.Helper()
	w.mkdir(filepath.Dir(path))
	if err := os.Symlink(target, path); err != nil {
		w.t.Fatal(err)
	}
}

// age gives a file the time of an hour ago times n, so that order is certain.
func (w *world) age(path string, d time.Duration) {
	w.t.Helper()
	at := w.now.Add(-d)
	if err := os.Chtimes(path, at, at); err != nil {
		w.t.Fatal(err)
	}
}

// host writes a transcript of the default account, in the folder Claude Code
// names after dir.
func (w *world) host(dir, name string, c *convo) string {
	return w.write(filepath.Join(w.home, ".claude", "projects", memhome.ClaudeProjectSlug(dir), name+".jsonl"), c.String())
}

func (w *world) account(acct, dir, name string, c *convo) string {
	return w.write(filepath.Join(w.data, "accounts", acct, "claude", "projects", memhome.ClaudeProjectSlug(dir), name+".jsonl"), c.String())
}

func (w *world) boxDir(key string) string {
	return filepath.Join(w.data, "boxstate", ".conversations", key)
}

func (w *world) box(key, slug, name string, c *convo) string {
	return w.write(filepath.Join(w.boxDir(key), slug, name+".jsonl"), c.String())
}

func (w *world) collect(p Project, skills ...string) Input {
	w.t.Helper()
	in, err := w.c.Collect(context.Background(), p, skills)
	if err != nil {
		w.t.Fatalf("Collect: %v", err)
	}
	return in
}

// convo writes one made-up transcript. tag starts the ids of its records, so
// that two of one tag are a conversation and its resumed copy.
type convo struct {
	sid, cwd, tag string
	n             int
	call          string
	at            time.Time
	b             strings.Builder
}

func (w *world) convo(tag, sid, cwd string) *convo {
	return &convo{sid: sid, cwd: cwd, tag: tag, at: w.now.Add(-2 * time.Hour).UTC().Truncate(time.Second)}
}

func (c *convo) String() string { return c.b.String() }

func (c *convo) record(typ string, more map[string]any) *convo {
	c.n++
	c.at = c.at.Add(time.Second)
	rec := map[string]any{"type": typ, "uuid": fmt.Sprintf("%s-%d", c.tag, c.n), "sessionId": c.sid, "cwd": c.cwd, "timestamp": c.at.Format(time.RFC3339)}
	for k, v := range more {
		rec[k] = v
	}
	line, err := json.Marshal(rec)
	if err != nil {
		panic(err)
	}
	c.b.Write(line)
	c.b.WriteByte('\n')
	return c
}

func (c *convo) say(text string) *convo {
	return c.record("user", map[string]any{"promptSource": "typed", "message": map[string]any{"role": "user", "content": text}})
}

func (c *convo) skill(name string) *convo {
	c.call = fmt.Sprintf("call-%s-%d", c.tag, c.n+1)
	return c.record("assistant", map[string]any{"message": map[string]any{"id": "m" + c.call, "role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": c.call, "name": "Skill", "input": map[string]any{"skill": name}}}}})
}

// loaded is the text the latest Skill call loaded from dir.
func (c *convo) loaded(dir, body string) *convo {
	return c.record("user", map[string]any{"isMeta": true, "sourceToolUseID": c.call, "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "text", "text": claudeBaseDir + dir + "\n\n" + body}}}})
}

// tool is a call of a tool on a file, and what came back.
func (c *convo) tool(name, path string, refused bool) *convo {
	call := fmt.Sprintf("tool-%s-%d", c.tag, c.n+1)
	c.record("assistant", map[string]any{"message": map[string]any{"id": "m" + call, "role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": call, "name": name,
			"input": map[string]any{"file_path": path, "content": "made up"}}}}})
	result := map[string]any{"type": "tool_result", "tool_use_id": call, "content": "made up"}
	if refused {
		result["is_error"] = true
	}
	return c.record("user", map[string]any{"message": map[string]any{"role": "user", "content": []any{result}}})
}

// wrote is a Write of the agent's that was done.
func (c *convo) wrote(paths ...string) *convo {
	for _, p := range paths {
		c.tool("Write", p, false)
	}
	return c
}

// boxedIn records folders as ones that were boxed in place.
func (w *world) boxedIn(dirs ...string) {
	b, err := json.Marshal(map[string]any{"version": 1, "workspaces": dirs})
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(filepath.Join(w.data, "boxed-workspaces.json"), string(b))
}

// clock is one that stands still for calls askings and is jump later after.
func (w *world) clock(calls int, jump time.Duration) {
	start := time.Now()
	w.c.Now = func() time.Time {
		if calls--; calls >= 0 {
			return start
		}
		return start.Add(jump)
	}
}

// sparse makes path a file of size bytes that takes no room on the disk.
func (w *world) sparse(path string, size int64) string {
	w.write(path, "")
	if err := os.Truncate(path, size); err != nil {
		w.t.Fatal(err)
	}
	return path
}

func (c *convo) command(name string) *convo {
	return c.record("user", map[string]any{"message": map[string]any{"role": "user",
		"content": "<command-name>/" + name + "</command-name>\n<command-message>" + name + "</command-message>"}})
}

// run is the short form of a conversation: the skill and one message.
func (w *world) run(tag, sid, cwd, skill, said string) *convo {
	return w.convo(tag, sid, cwd).skill(skill).say(said)
}

// sideSaid is every message of the runs of one side, sorted.
func sideSaid(in Input, tier Tier) []string {
	out := []string{}
	for _, r := range in.Runs {
		if r.Tier != tier {
			continue
		}
		for _, m := range r.Messages {
			out = append(out, m.Text)
		}
	}
	slices.Sort(out)
	return out
}

func wantSaid(t *testing.T, in Input, tier Tier, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := sideSaid(in, tier); !slices.Equal(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("%s messages %q, want %q (not read: %q)", tier, got, want, in.NotRead)
	}
}

func notRead(in Input) string { return strings.Join(in.NotRead, "\n") }

func wantLine(t *testing.T, in Input, parts ...string) {
	t.Helper()
	for _, line := range in.NotRead {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) }) {
			return
		}
	}
	t.Errorf("no line of NotRead holds %q: %q", parts, in.NotRead)
}

func skillNamed(t *testing.T, in Input, name string) Skill {
	t.Helper()
	for _, s := range in.Skills {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no skill %s in %+v", name, in.Skills)
	return Skill{}
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// skillFile is a made-up SKILL.md.
func skillFile(name, body string) string {
	return "---\nname: " + name + "\ndescription: made up\n---\n\n" + body + "\n"
}
