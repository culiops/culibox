package health

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/box"
)

func TestParseDockerSize(t *testing.T) {
	ok := map[string]int64{
		"0B":     0,
		"512kB":  512_000,
		"1.5MB":  1_500_000,
		"21.7GB": 21_700_000_000,
		"1.1TB":  1_100_000_000_000,
		"3KB":    3000,
		// go-units prints %.3g: a size in [999.5, 1000) of a unit is an exponent
		"1e+03MB":   1_000_000_000,
		"1e+03kB":   1_000_000,
		"1e+03GB":   1_000_000_000_000,
		"1.5e+03MB": 1_500_000_000,
	}
	for in, want := range ok {
		got, err := parseDockerSize(in)
		if err != nil || got != want {
			t.Errorf("parseDockerSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "GB", "abc", "12", "1.5XB", "--1GB", "1.5.2GB", "1e+MB", "1e+03", "e+03MB"} {
		if _, err := parseDockerSize(in); err == nil {
			t.Errorf("parseDockerSize(%q) = nil error, want an error", in)
		}
	}
}

const dfJSON = `{"Active":"3","Reclaimable":"14.5GB (66%)","Size":"21.7GB","TotalCount":"9","Type":"Images"}
{"Active":"1","Reclaimable":"0B (0%)","Size":"12.3MB","TotalCount":"2","Type":"Containers"}
{"Active":"2","Reclaimable":"1.5MB (30%)","Size":"5MB","TotalCount":"4","Type":"Local Volumes"}
{"Active":"0","Reclaimable":"3.1GB","Size":"3.1GB","TotalCount":"40","Type":"Build Cache"}
`

func TestParseSystemDF(t *testing.T) {
	img, ctr, vol, cache, err := parseSystemDF(dfJSON)
	if err != nil {
		t.Fatal(err)
	}
	if want := (DockerUse{21_700_000_000, 14_500_000_000}); img != want {
		t.Errorf("images = %+v, want %+v", img, want)
	}
	if want := (DockerUse{12_300_000, 0}); ctr != want {
		t.Errorf("containers = %+v, want %+v", ctr, want)
	}
	if want := (DockerUse{5_000_000, 1_500_000}); vol != want {
		t.Errorf("volumes = %+v, want %+v", vol, want)
	}
	if want := (DockerUse{3_100_000_000, 3_100_000_000}); cache != want {
		t.Errorf("build cache = %+v, want %+v", cache, want)
	}
}

func TestParseSystemDFRefusesIncomplete(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(dfJSON), "\n")
	for name, in := range map[string]string{
		"missing row": strings.Join(lines[:3], "\n"),
		"not json":    "Images 1GB",
		"bad size":    strings.Replace(dfJSON, `"21.7GB"`, `"lots"`, 1),
		"empty":       "",
	} {
		if _, _, _, _, err := parseSystemDF(in); err == nil {
			t.Errorf("%s: want an error, not zeros", name)
		}
	}
}

func TestSumImagesDedupes(t *testing.T) {
	out := "abc123 1GB\nabc123 1GB\ndef456 500MB\n\n"
	if got, ok := sumImages(out); !ok || got != 1_500_000_000 {
		t.Errorf("sumImages = %d, %v, want 1.5e9, true (a second tag of one ID counts once)", got, ok)
	}
	if got, ok := sumImages("abc 1e+03MB\n"); !ok || got != 1_000_000_000 {
		t.Errorf("sumImages(exponent) = %d, %v, want 1e9, true", got, ok)
	}
	if got, ok := sumImages(""); !ok || got != 0 {
		t.Errorf("sumImages(empty) = %d, %v, want 0, true (no images is a real 0)", got, ok)
	}
	for _, bad := range []string{"abc123 1GB\nnot-a-line\n", "abc123 1GB\ndef456 lots\n", "abc123 1GB\n 5MB\n"} {
		if got, ok := sumImages(bad); ok {
			t.Errorf("sumImages(%q) = %d, true; a line that does not parse must make the total unavailable", bad, got)
		}
	}
}

func TestSumContainerSizes(t *testing.T) {
	out := "12.3MB (virtual 4.5GB)\n0B (virtual 4.5GB)\n1kB (virtual 1GB)\n"
	if got, ok := sumContainerSizes(out); !ok || got != 12_301_000 {
		t.Errorf("sumContainerSizes = %d, %v, want 12301000, true (the first number of each line)", got, ok)
	}
	if got, ok := sumContainerSizes("1e+03MB (virtual 1e+03GB)\n"); !ok || got != 1_000_000_000 {
		t.Errorf("sumContainerSizes(exponent) = %d, %v, want 1e9, true", got, ok)
	}
	if got, ok := sumContainerSizes(""); !ok || got != 0 {
		t.Errorf("sumContainerSizes(empty) = %d, %v, want 0, true", got, ok)
	}
	if got, ok := sumContainerSizes("12.3MB (virtual 4.5GB)\nN/A\n"); ok {
		t.Errorf("sumContainerSizes(malformed line) = %d, true; want unavailable", got)
	}
}

func TestMeasureDockerMalformedLineIsUnavailable(t *testing.T) {
	f := &fakeDocker{out: map[string]string{
		"system df": dfJSON,
		"image ls":  "abc 1GB\ndef ???\n",
		"ps -a":     "2MB (virtual 1GB)\nbroken\n",
	}}
	ds := MeasureDocker(context.Background(), f, "dev", ScopeMachine)
	if ds.CuliBoxImages != nil {
		t.Errorf("CuliBoxImages = %d, want nil (a line did not parse: no silently low total)", *ds.CuliBoxImages)
	}
	if ds.BoxContainers != nil {
		t.Errorf("BoxContainers = %d, want nil", *ds.BoxContainers)
	}
	if ds.Unavailable != "" || ds.Images.Bytes == 0 {
		t.Errorf("system df part must survive: %+v", ds)
	}
}

type fakeDocker struct {
	calls [][]string
	out   map[string]string // by first two argv words
	err   map[string]error
}

func (f *fakeDocker) Stdout(ctx context.Context, args []string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	if _, ok := ctx.Deadline(); !ok {
		return "", errors.New("docker call without a timeout")
	}
	k := args[0]
	if len(args) > 1 {
		k += " " + args[1]
	}
	if e := f.err[k]; e != nil {
		return "", e
	}
	return f.out[k], nil
}

func TestMeasureDockerArgs(t *testing.T) {
	f := &fakeDocker{out: map[string]string{
		"system df": dfJSON,
		"image ls":  "abc 1GB\nabc 1GB\n",
		"ps -a":     "2MB (virtual 1GB)\n",
	}}
	ds := MeasureDocker(context.Background(), f, "dev", ScopeMachine)
	want := [][]string{
		{"system", "df", "--format", "{{json .}}"},
		{"image", "ls", "--filter", "label=" + boximage.LabelHash, "--format", "{{.ID}} {{.Size}}"},
		{"ps", "-a", "--size", "--filter", "label=io.culiops.agent-box.instance=dev", "--format", "{{.Size}}"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("argv = %q\nwant   %q", f.calls, want)
	}
	if ds.Unavailable != "" || ds.Scope != ScopeMachine || ds.Images.Bytes != 21_700_000_000 {
		t.Errorf("df part wrong: %+v", ds)
	}
	if ds.CuliBoxImages == nil || *ds.CuliBoxImages != 1_000_000_000 {
		t.Errorf("CuliBoxImages = %v, want 1e9", ds.CuliBoxImages)
	}
	if ds.BoxContainers == nil || *ds.BoxContainers != 2_000_000 {
		t.Errorf("BoxContainers = %v, want 2e6", ds.BoxContainers)
	}
	if ds.At.IsZero() {
		t.Error("At is not set")
	}

	f = &fakeDocker{out: map[string]string{"system df": dfJSON}}
	ds = MeasureDocker(context.Background(), f, "dev", ScopeCuliBox)
	if len(f.calls) != 1 || f.calls[0][0] != "system" {
		t.Errorf("scope culibox: calls = %q, want only system df", f.calls)
	}
	if ds.CuliBoxImages != nil || ds.BoxContainers != nil {
		t.Errorf("scope culibox: machine-only parts set: %+v", ds)
	}
}

func TestMeasureDockerPartsFailAlone(t *testing.T) {
	boom := errors.New("docker: /var/lib/docker/secret exploded")
	f := &fakeDocker{
		out: map[string]string{"system df": dfJSON, "ps -a": "1MB (virtual 1GB)"},
		err: map[string]error{"image ls": boom},
	}
	ds := MeasureDocker(context.Background(), f, "dev", ScopeMachine)
	if ds.CuliBoxImages != nil {
		t.Errorf("CuliBoxImages = %d, want nil after a failed image ls", *ds.CuliBoxImages)
	}
	if ds.BoxContainers == nil || ds.Unavailable != "" || ds.Images.Bytes == 0 {
		t.Errorf("the other parts must survive: %+v", ds)
	}

	f = &fakeDocker{
		out: map[string]string{"image ls": "a 1GB", "ps -a": "1MB (virtual 1GB)"},
		err: map[string]error{"system df": boom},
	}
	ds = MeasureDocker(context.Background(), f, "dev", ScopeMachine)
	if ds.Unavailable == "" || strings.Contains(ds.Unavailable, "secret") {
		t.Errorf("Unavailable = %q: want fixed text, never docker's error", ds.Unavailable)
	}
	if ds.CuliBoxImages == nil || ds.BoxContainers == nil {
		t.Errorf("a failed system df must not blank the other parts: %+v", ds)
	}

	f = &fakeDocker{out: map[string]string{"system df": "garbage"}}
	if ds = MeasureDocker(context.Background(), f, "dev", ScopeCuliBox); ds.Unavailable == "" {
		t.Error("unparseable system df must be unavailable, not zeros")
	}
}

func TestMeasureDockerCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeDocker{err: map[string]error{"system df": context.Canceled}}
	ds := MeasureDocker(ctx, f, "dev", ScopeCuliBox)
	if ds.Unavailable != "docker took too long to answer" {
		t.Errorf("Unavailable = %q", ds.Unavailable)
	}
}

func TestDockerRootDirRefusals(t *testing.T) {
	view := func(v box.DaemonView, err error) func(context.Context) (box.DaemonView, error) {
		return func(context.Context) (box.DaemonView, error) { return v, err }
	}
	missing := t.TempDir() + "/nope"
	file := t.TempDir() + "/file"
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cases := []struct {
		name      string
		v         box.DaemonView
		verr      error
		info      string
		wantInfo  bool
		path, why string
	}{
		{"docker desktop by OS", box.DaemonView{OperatingSystem: "Docker Desktop", Endpoint: "unix:///x"}, nil, "", false, "", "Docker Desktop: its disk is inside its own VM"},
		{"docker desktop by name", box.DaemonView{Name: "docker-desktop"}, nil, "", false, "", "Docker Desktop: its disk is inside its own VM"},
		{"remote tcp", box.DaemonView{Endpoint: "tcp://10.0.0.2:2375"}, nil, "", false, "", "remote docker daemon"},
		{"remote ssh", box.DaemonView{Endpoint: "ssh://me@host"}, nil, "", false, "", "remote docker daemon"},
		{"remote scheme-less", box.DaemonView{Endpoint: "10.0.0.2:2375"}, nil, "", false, "", "remote docker daemon"},
		{"root not here", box.DaemonView{Endpoint: "unix:///var/run/docker.sock"}, nil, missing, true, "", "docker's data folder is not on this machine"},
		{"root is a file", box.DaemonView{Endpoint: "unix:///var/run/docker.sock"}, nil, file, true, "", "docker's data folder is not on this machine"},
		{"view fails", box.DaemonView{}, errors.New("down"), "", false, "", "docker did not answer"},
		{"ok unix", box.DaemonView{Endpoint: "unix:///var/run/docker.sock"}, nil, dir + "\n", true, dir, ""},
		{"ok endpoint unread", box.DaemonView{}, nil, dir, true, dir, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeDocker{out: map[string]string{"info --format": c.info}}
			path, why := DockerRootDir(context.Background(), f, view(c.v, c.verr))
			if path != c.path || why != c.why {
				t.Errorf("= (%q, %q), want (%q, %q)", path, why, c.path, c.why)
			}
			if (len(f.calls) > 0) != c.wantInfo {
				t.Errorf("docker calls = %q, want info call: %v", f.calls, c.wantInfo)
			}
			if c.wantInfo && !reflect.DeepEqual(f.calls[0], []string{"info", "--format", "{{.DockerRootDir}}"}) {
				t.Errorf("argv = %q", f.calls[0])
			}
		})
	}
}
