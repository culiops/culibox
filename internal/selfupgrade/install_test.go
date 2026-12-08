package selfupgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// rewriteTransport sends every request to the test server, whatever its URL.
type rewriteTransport struct{ host string }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme = "http"
	r2.URL.Host = rt.host
	return http.DefaultTransport.RoundTrip(r2)
}

type insEnv struct {
	t       *testing.T
	srv     *httptest.Server
	dir     string
	exe     string
	tag     string // the release the stand-in serves
	tarball []byte
	sums    string // "" = the correct line
	apiSum  string // "" = the tarball's real digest
	apiSize int64  // 0 = the tarball's real length; the API size is never trusted

	// tarballHandler, when set, serves the tarball request itself.
	tarballHandler http.HandlerFunc
	sumsHandler    http.HandlerFunc

	mu       sync.Mutex
	reqs     []string
	steps    []string
	order    []string // "verify" and "exec" in call order
	execArgs [][]string
	logs     []string
	verifyFn func(ctx context.Context, tag, digest string) error
	execOut  string // "" = "culibox <tag> (abc)\n"
}

const oldBin = "OLD-BINARY"

func newInsEnv(t *testing.T) *insEnv {
	t.Helper()
	e := &insEnv{t: t, tag: "v0.62.0", dir: t.TempDir()}
	e.exe = filepath.Join(e.dir, "culibox")
	if err := os.WriteFile(e.exe, []byte(oldBin), 0o755); err != nil {
		t.Fatal(err)
	}
	e.tarball = buildTarball(t, releaseEnts("NEW-BINARY", "NEW-ABDUCO")...)
	e.srv = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *insEnv) serve(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.reqs = append(e.reqs, r.URL.Path)
	e.mu.Unlock()
	tarName := AssetName(e.tag, "linux", "amd64")
	switch r.URL.Path {
	case "/repos/culiops/culibox/releases/latest":
		sum := sha256.Sum256(e.tarball)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		if e.apiSum != "" {
			digest = e.apiSum
		}
		size := int64(len(e.tarball))
		if e.apiSize != 0 {
			size = e.apiSize
		}
		rel := fakeRelease{
			Tag:       e.tag,
			HTMLURL:   "https://github.com/culiops/culibox/releases/tag/" + e.tag,
			Published: "2026-12-01T10:00:00Z",
			Assets: []fakeAsset{
				{tarName, dl(e.tag, tarName), digest, size},
				{"SHA256SUMS", dl(e.tag, "SHA256SUMS"), testDigest, 100},
			},
		}
		w.Write(mustJSON(e.t, rel))
	case "/culiops/culibox/releases/download/" + e.tag + "/" + tarName:
		if e.tarballHandler != nil {
			e.tarballHandler(w, r)
			return
		}
		w.Write(e.tarball)
	case "/culiops/culibox/releases/download/" + e.tag + "/SHA256SUMS":
		if e.sumsHandler != nil {
			e.sumsHandler(w, r)
			return
		}
		line := e.sums
		if line == "" {
			sum := sha256.Sum256(e.tarball)
			line = hex.EncodeToString(sum[:]) + "  " + tarName + "\n"
		}
		w.Write([]byte(line))
	default:
		http.NotFound(w, r)
	}
}

func (e *insEnv) installer() *Installer {
	return &Installer{
		Client:  &http.Client{Transport: rewriteTransport{host: e.srv.Listener.Addr().String()}},
		API:     "https://api.github.com",
		Current: "v0.61.0",
		Release: true,
		Exe:     e.exe,
		GOOS:    "linux",
		GOARCH:  "amd64",
		Verify: func(ctx context.Context, tag, digest string) error {
			e.mu.Lock()
			e.order = append(e.order, "verify")
			fn := e.verifyFn
			e.mu.Unlock()
			if fn != nil {
				return fn(ctx, tag, digest)
			}
			return nil
		},
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.order = append(e.order, "exec")
			e.execArgs = append(e.execArgs, append([]string{name}, args...))
			if e.execOut != "" {
				return []byte(e.execOut), nil
			}
			return []byte("culibox " + e.tag + " (abc)\n"), nil
		},
		Step: func(s string) { e.mu.Lock(); e.steps = append(e.steps, s); e.mu.Unlock() },
		Logf: func(f string, a ...any) {
			e.mu.Lock()
			e.logs = append(e.logs, fmt.Sprintf(f, a...))
			e.mu.Unlock()
		},
	}
}

func (e *insEnv) downloads() []string {
	var d []string
	for _, p := range e.reqs {
		if strings.Contains(p, "/releases/download/") {
			d = append(d, p)
		}
	}
	return d
}

func (e *insEnv) wantSteps(want ...string) {
	e.t.Helper()
	if got := strings.Join(e.steps, ","); got != strings.Join(want, ",") {
		e.t.Fatalf("steps = [%s], want [%s]", got, strings.Join(want, " "))
	}
}

func (e *insEnv) names() []string {
	ents, err := os.ReadDir(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	var n []string
	for _, x := range ents {
		n = append(n, x.Name())
	}
	sort.Strings(n)
	return n
}

// wantOnly fails unless the install directory holds exactly these names.
func (e *insEnv) wantOnly(names ...string) {
	e.t.Helper()
	sort.Strings(names)
	if got, want := strings.Join(e.names(), ","), strings.Join(names, ","); got != want {
		e.t.Fatalf("directory holds [%s], want [%s]", got, want)
	}
}

func (e *insEnv) wantExe(body string) {
	e.t.Helper()
	b, err := os.ReadFile(e.exe)
	if err != nil || string(b) != body {
		e.t.Fatalf("%s = %q, %v; want %q", e.exe, b, err, body)
	}
}

func wantNothingChanged(t *testing.T, err error, k Kind) {
	t.Helper()
	wantKind(t, err, k)
	var ie *Error
	errors.As(err, &ie)
	if !ie.NothingChanged {
		t.Fatalf("NothingChanged = false for %v", err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallHappyPath(t *testing.T) {
	e := newInsEnv(t)
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
	if got := readFile(t, e.exe+".prev"); got != oldBin {
		t.Fatalf(".prev = %q", got)
	}
	if got := readFile(t, filepath.Join(e.dir, "abduco")); got != "NEW-ABDUCO" {
		t.Fatalf("abduco = %q", got)
	}
	e.wantSteps("checking", "downloading", "verifying", "installing")
	e.wantOnly("culibox", "culibox.prev", "abduco")
	if res.From != "v0.61.0" || res.To != "v0.62.0" || res.Exe != e.exe || res.Prev != e.exe+".prev" {
		t.Fatalf("result = %+v", res)
	}
	for _, f := range []string{e.exe, e.exe + ".prev", filepath.Join(e.dir, "abduco")} {
		if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v", f, fi.Mode().Perm())
		}
	}
	// Exactly one lookup, one tarball, one SHA256SUMS.
	if n := len(e.reqs); n != 3 {
		t.Fatalf("requests = %v", e.reqs)
	}
	if got := strings.Join(e.order, ","); got != "verify,exec" {
		t.Fatalf("order = %s", got)
	}
	if len(e.execArgs) != 1 || filepath.Base(e.execArgs[0][0]) != "culibox" || e.execArgs[0][1] != "version" {
		t.Fatalf("exec = %v", e.execArgs)
	}
	if filepath.Dir(e.execArgs[0][0]) == e.dir {
		t.Fatalf("smoke test ran %s, which is not in the work directory", e.execArgs[0][0])
	}
	if len(e.logs) == 0 {
		t.Fatal("nothing was logged")
	}
}

func TestInstallWantMatches(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	in.Want = "v0.62.0"
	if _, err := in.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
}

func TestInstallVerifyGetsTagAndDigest(t *testing.T) {
	e := newInsEnv(t)
	sum := sha256.Sum256(e.tarball)
	var gotTag, gotDigest string
	e.verifyFn = func(_ context.Context, tag, digest string) error { gotTag, gotDigest = tag, digest; return nil }
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotTag != "v0.62.0" || gotDigest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("Verify(%q, %q)", gotTag, gotDigest)
	}
}

func TestInstallProvenanceFailsNothingChanged(t *testing.T) {
	e := newInsEnv(t)
	e.verifyFn = func(context.Context, string, string) error { return errors.New("no attestation") }
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Provenance)
	e.wantExe(oldBin)
	e.wantOnly("culibox")
	if len(e.execArgs) != 0 {
		t.Fatalf("Exec was called before provenance passed: %v", e.execArgs)
	}
	e.wantSteps("checking", "downloading", "verifying")
}

func TestInstallChecksumMismatch(t *testing.T) {
	wrong := strings.Repeat("ab", 32)
	cases := map[string]func(e *insEnv){
		"api digest differs": func(e *insEnv) { e.apiSum = "sha256:" + wrong },
		"sums line differs": func(e *insEnv) {
			e.sums = wrong + "  " + AssetName(e.tag, "linux", "amd64") + "\n"
		},
		"sums has no line for the file": func(e *insEnv) { e.sums = wrong + "  other.tar.gz\n" },
		"sums line twice": func(e *insEnv) {
			sum := sha256.Sum256(e.tarball)
			l := hex.EncodeToString(sum[:]) + "  " + AssetName(e.tag, "linux", "amd64") + "\n"
			e.sums = l + l
		},
		"sums line malformed": func(e *insEnv) {
			sum := sha256.Sum256(e.tarball)
			e.sums = hex.EncodeToString(sum[:]) + "\t" + AssetName(e.tag, "linux", "amd64") + "\n"
		},
		"sums line has a prefix on the name": func(e *insEnv) {
			sum := sha256.Sum256(e.tarball)
			e.sums = hex.EncodeToString(sum[:]) + "  ./" + AssetName(e.tag, "linux", "amd64") + "\n"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newInsEnv(t)
			setup(e)
			_, err := e.installer().Install(context.Background())
			wantNothingChanged(t, err, Checksum)
			e.wantExe(oldBin)
			e.wantOnly("culibox")
			if len(e.order) != 0 {
				t.Fatalf("Verify or Exec ran after a checksum failure: %v", e.order)
			}
		})
	}
}

func TestInstallSumsBinaryAndUppercaseForms(t *testing.T) {
	e := newInsEnv(t)
	sum := sha256.Sum256(e.tarball)
	// Binary-mode marker, upper-case hex, other lines around it.
	e.sums = strings.Repeat("00", 32) + "  other\n\n" + strings.ToUpper(hex.EncodeToString(sum[:])) + " *" + AssetName(e.tag, "linux", "amd64") + "\n"
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
}

func TestInstallTruncatedDownload(t *testing.T) {
	e := newInsEnv(t)
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(e.tarball)+500))
		w.Write(e.tarball)
		// returning with fewer bytes than declared closes the connection
	}
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Download)
	e.wantExe(oldBin)
	e.wantOnly("culibox")
	if len(e.order) != 0 {
		t.Fatalf("ran %v", e.order)
	}
}

func TestInstallTruncatedSums(t *testing.T) {
	e := newInsEnv(t)
	e.sumsHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "500")
		w.Write([]byte("abc"))
	}
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Download)
	e.wantOnly("culibox")
}

func TestInstallOversizeTarball(t *testing.T) {
	t.Run("declared", func(t *testing.T) {
		e := newInsEnv(t)
		lowerCaps(t, 0, int64(len(e.tarball))-1, 0)
		_, err := e.installer().Install(context.Background())
		wantNothingChanged(t, err, Download)
		e.wantExe(oldBin)
		e.wantOnly("culibox")
	})
	t.Run("declared length is refused before reading", func(t *testing.T) {
		e := newInsEnv(t)
		lowerCaps(t, 0, 1024, 0)
		e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			select { // a client that tried to read the body would wait here
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}
		start := time.Now()
		_, err := e.installer().Install(context.Background())
		wantNothingChanged(t, err, Download)
		if time.Since(start) > time.Second {
			t.Fatal("the declared Content-Length was not refused up front")
		}
		e.wantOnly("culibox")
	})
	t.Run("streamed", func(t *testing.T) {
		e := newInsEnv(t)
		lowerCaps(t, 0, int64(len(e.tarball))-1, 0)
		e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
			// Flushing first makes the response chunked: no Content-Length to check.
			w.(http.Flusher).Flush()
			w.Write(e.tarball)
		}
		_, err := e.installer().Install(context.Background())
		wantNothingChanged(t, err, Download)
		e.wantOnly("culibox")
	})
	t.Run("sums", func(t *testing.T) {
		e := newInsEnv(t)
		lowerCaps(t, 0, 0, 10)
		_, err := e.installer().Install(context.Background())
		wantNothingChanged(t, err, Download)
		e.wantOnly("culibox")
	})
	for name, size := range map[string]int64{"smaller": 1, "huge": 1 << 40} {
		t.Run("the API size is not trusted, "+name, func(t *testing.T) {
			// The release JSON lies about the size: the install neither refuses on a
			// huge one nor truncates at a small one; the real body and the caps decide.
			e := newInsEnv(t)
			e.apiSize = size
			if _, err := e.installer().Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.wantExe("NEW-BINARY")
		})
	}
}

func TestInstallDownloadStatusNotOK(t *testing.T) {
	e := newInsEnv(t)
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", 404) }
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Download)
	e.wantOnly("culibox")
}

func TestInstallRefusesPlainHTTPRedirect(t *testing.T) {
	e := newInsEnv(t)
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://downloads.example.com/x.tar.gz", http.StatusFound)
	}
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Download)
	e.wantOnly("culibox")
	for _, p := range e.reqs {
		if strings.Contains(p, "x.tar.gz") {
			t.Fatalf("the http redirect was followed: %v", e.reqs)
		}
	}
}

func TestInstallFollowsHTTPSRedirect(t *testing.T) {
	e := newInsEnv(t)
	tarName := AssetName(e.tag, "linux", "amd64")
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://release-assets.example.com/blob/"+tarName, http.StatusFound)
	}
	e.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/blob/") {
			w.Write(e.tarball)
			return
		}
		e.serve(w, r)
	})
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
}

func TestInstallRedirectCapAndChain(t *testing.T) {
	e := newInsEnv(t)
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path+"x", http.StatusFound) // never ends
	}
	e.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ".tar.gzx") {
			http.Redirect(w, r, "https://github.com"+r.URL.Path+"x", http.StatusFound)
			return
		}
		e.serve(w, r)
	})
	in := e.installer()
	var chained int
	in.Client.CheckRedirect = func(*http.Request, []*http.Request) error { chained++; return nil }
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Download)
	if chained == 0 || chained > 10 {
		t.Fatalf("the caller's CheckRedirect ran %d times", chained)
	}
	e.wantOnly("culibox")
}

func TestInstallDoesNotMutateCallerClient(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	if _, err := in.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if in.Client.CheckRedirect != nil {
		t.Fatal("Install changed the caller's client")
	}
}

func TestInstallSmokeFails(t *testing.T) {
	for name, out := range map[string]string{
		"older tag":   "culibox v0.61.0 (abc)\n",
		"prefix only": "culibox v0.62.0\n",
		"longer tag":  "culibox v0.62.01 (abc)\n",
		"other name":  "notculibox v0.62.0 (abc)\n",
	} {
		t.Run(name, func(t *testing.T) {
			e := newInsEnv(t)
			e.execOut = out
			_, err := e.installer().Install(context.Background())
			wantNothingChanged(t, err, Smoke)
			e.wantExe(oldBin)
			e.wantOnly("culibox")
		})
	}
	t.Run("exec error", func(t *testing.T) {
		e := newInsEnv(t)
		in := e.installer()
		in.Exec = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("killed") }
		_, err := in.Install(context.Background())
		wantNothingChanged(t, err, Smoke)
		e.wantOnly("culibox")
	})
}

func TestInstallNotNewer(t *testing.T) {
	for _, cur := range []string{"v0.62.0", "v0.63.0", "v1.0.0"} {
		t.Run(cur, func(t *testing.T) {
			e := newInsEnv(t)
			in := e.installer()
			in.Current = cur
			_, err := in.Install(context.Background())
			wantNothingChanged(t, err, NotNewer)
			if d := e.downloads(); len(d) != 0 {
				t.Fatalf("downloads: %v", d)
			}
			e.wantSteps("checking")
			e.wantOnly("culibox")
		})
	}
}

func TestInstallStaleWant(t *testing.T) {
	e := newInsEnv(t)
	e.tag = "v0.63.0"
	in := e.installer()
	in.Want = "v0.62.0"
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Stale)
	if d := e.downloads(); len(d) != 0 {
		t.Fatalf("downloads: %v", d)
	}
	e.wantSteps("checking")
	e.wantExe(oldBin)
	e.wantOnly("culibox")
}

func TestInstallNotRelease(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	in.Release = false
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, NotRelease)
	if len(e.reqs) != 0 || len(e.steps) != 0 {
		t.Fatalf("requests %v steps %v", e.reqs, e.steps)
	}
}

func TestInstallBadWantIsRefusedBeforeAnyRequest(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	in.Want = "v0.62.0-rc1"
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Unexpected)
	if len(e.reqs) != 0 {
		t.Fatalf("requests %v", e.reqs)
	}
}

func TestInstallMissingHooksRefuse(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	in.Verify = nil // no provenance check means no install
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Unexpected)
	if len(e.reqs) != 0 {
		t.Fatalf("requests %v", e.reqs)
	}
}

func TestInstallUnwritableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a 0555 directory")
	}
	e := newInsEnv(t)
	if err := os.Chmod(e.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.dir, 0o755) })
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, NotWritable)
	if len(e.reqs) != 0 {
		t.Fatalf("requests %v", e.reqs)
	}
	e.wantExe(oldBin)
}

func TestInstallRefusesSymlinkExe(t *testing.T) {
	e := newInsEnv(t)
	link := filepath.Join(e.dir, "culibox-link")
	if err := os.Symlink(e.exe, link); err != nil {
		t.Fatal(err)
	}
	in := e.installer()
	in.Exe = link
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Unexpected)
	if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want it to say symlink", err)
	}
	if len(e.reqs) != 0 {
		t.Fatalf("requests %v", e.reqs)
	}
	e.wantExe(oldBin)
	e.wantOnly("culibox", "culibox-link")
}

func TestInstallMissingExeIsRefused(t *testing.T) {
	e := newInsEnv(t)
	in := e.installer()
	in.Exe = filepath.Join(e.dir, "nope")
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Unexpected)
	if len(e.reqs) != 0 {
		t.Fatalf("requests %v", e.reqs)
	}
}

func TestInstallLookupFailureKeepsKind(t *testing.T) {
	e := newInsEnv(t)
	e.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Unreachable)
	e.wantSteps("checking")
}

func TestInstallNamesFollowExe(t *testing.T) {
	e := newInsEnv(t)
	other := filepath.Join(e.dir, "cb")
	if err := os.Rename(e.exe, other); err != nil {
		t.Fatal(err)
	}
	e.exe = other
	var sawTmp string
	e.verifyFn = func(context.Context, string, string) error {
		ents, _ := os.ReadDir(e.dir)
		for _, x := range ents {
			if strings.Contains(x.Name(), "upgrade") {
				sawTmp = x.Name()
			}
		}
		return nil
	}
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sawTmp, ".cb-upgrade-") {
		t.Fatalf("work directory %q, want .cb-upgrade-<random>", sawTmp)
	}
	e.wantOnly("cb", "cb.prev", "abduco")
	e.wantExe("NEW-BINARY")
}

func TestInstallWorkDirName(t *testing.T) {
	e := newInsEnv(t)
	var sawTmp string
	var mode os.FileMode
	e.verifyFn = func(context.Context, string, string) error {
		ents, _ := os.ReadDir(e.dir)
		for _, x := range ents {
			if strings.HasPrefix(x.Name(), ".culibox-upgrade-") {
				sawTmp = x.Name()
				fi, _ := x.Info()
				mode = fi.Mode().Perm()
			}
		}
		return nil
	}
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sawTmp == "" || mode != 0o700 {
		t.Fatalf("work directory %q mode %v, want .culibox-upgrade-<random> 0700", sawTmp, mode)
	}
}

func TestInstallAbducoDirectory(t *testing.T) {
	e := newInsEnv(t)
	ad := filepath.Join(e.dir, "abduco")
	if err := os.Mkdir(ad, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(ad, "keep"), []byte("k"), 0o644)
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "directory") {
		t.Fatalf("notes = %v", res.Notes)
	}
	if readFile(t, filepath.Join(ad, "keep")) != "k" {
		t.Fatal("the abduco directory was touched")
	}
	e.wantOnly("culibox", "culibox.prev", "abduco")
}

func TestInstallAbducoCreatedWhenAbsent(t *testing.T) {
	e := newInsEnv(t)
	pathDir := t.TempDir()
	pathAbduco := filepath.Join(pathDir, "abduco")
	os.WriteFile(pathAbduco, []byte("PATH-ABDUCO"), 0o755)
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(e.dir, "abduco")); got != "NEW-ABDUCO" {
		t.Fatalf("abduco = %q", got)
	}
	if readFile(t, pathAbduco) != "PATH-ABDUCO" {
		t.Fatal("an abduco elsewhere was touched")
	}
	if len(res.Notes) != 0 {
		t.Fatalf("notes = %v", res.Notes)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco")
}

func TestInstallAbducoReplacedKeepsPrev(t *testing.T) {
	e := newInsEnv(t)
	ad := filepath.Join(e.dir, "abduco")
	os.WriteFile(ad, []byte("OLD-ABDUCO"), 0o755)
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, ad) != "NEW-ABDUCO" || readFile(t, ad+".prev") != "OLD-ABDUCO" {
		t.Fatalf("abduco %q prev %q", readFile(t, ad), readFile(t, ad+".prev"))
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "abduco.prev") {
		t.Fatalf("notes = %v", res.Notes)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco", "abduco.prev")
}

func TestInstallAbducoIdenticalSkipped(t *testing.T) {
	e := newInsEnv(t)
	ad := filepath.Join(e.dir, "abduco")
	os.WriteFile(ad, []byte("NEW-ABDUCO"), 0o755)
	os.WriteFile(ad+".prev", []byte("KEEP-PREV"), 0o755)
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readFile(t, ad+".prev") != "KEEP-PREV" {
		t.Fatal("an identical abduco rewrote abduco.prev")
	}
	e.wantOnly("culibox", "culibox.prev", "abduco", "abduco.prev")
}

func TestInstallAbducoSymlinkReplacedNotFollowed(t *testing.T) {
	e := newInsEnv(t)
	target := filepath.Join(t.TempDir(), "brew-abduco")
	os.WriteFile(target, []byte("BREW-ABDUCO"), 0o755)
	ad := filepath.Join(e.dir, "abduco")
	if err := os.Symlink(target, ad); err != nil {
		t.Fatal(err)
	}
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, target) != "BREW-ABDUCO" {
		t.Fatal("the symlink target was written")
	}
	fi, _ := os.Lstat(ad)
	if fi.Mode()&os.ModeSymlink != 0 || readFile(t, ad) != "NEW-ABDUCO" {
		t.Fatalf("abduco not replaced by a regular file: %v", fi.Mode())
	}
	if got := readFile(t, ad+".prev"); got != "BREW-ABDUCO" {
		t.Fatalf("abduco.prev = %q, want the bytes the link pointed at", got)
	}
	if pfi, _ := os.Lstat(ad + ".prev"); pfi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("abduco.prev is a link")
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "link") {
		t.Fatalf("notes = %v", res.Notes)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco", "abduco.prev")
}

func TestInstallAbducoDanglingSymlinkReplaced(t *testing.T) {
	e := newInsEnv(t)
	ad := filepath.Join(e.dir, "abduco")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), ad); err != nil {
		t.Fatal(err)
	}
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, ad) != "NEW-ABDUCO" || len(res.Notes) == 0 {
		t.Fatalf("abduco %q notes %v", readFile(t, ad), res.Notes)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco")
}

func TestInstallAbducoSymlinkToIdenticalSkipped(t *testing.T) {
	e := newInsEnv(t)
	target := filepath.Join(t.TempDir(), "abduco-real")
	os.WriteFile(target, []byte("NEW-ABDUCO"), 0o755)
	ad := filepath.Join(e.dir, "abduco")
	os.Symlink(target, ad)
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(ad); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("an identical abduco behind a link replaced the link")
	}
	e.wantOnly("culibox", "culibox.prev", "abduco")
}

// installPromptly fails the test when Install does not return within a few seconds,
// as it would if it opened a FIFO that has no writer.
func installPromptly(t *testing.T, e *insEnv) (Result, error) {
	t.Helper()
	type out struct {
		res Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, err := e.installer().Install(context.Background())
		ch <- out{r, err}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-time.After(5 * time.Second):
		t.Fatal("Install did not return: it is stuck on a FIFO")
		return Result{}, nil
	}
}

func TestInstallAbducoFIFOSkipped(t *testing.T) {
	for name, mk := range map[string]func(t *testing.T, ad string){
		"fifo": func(t *testing.T, ad string) {
			if err := syscallMkfifo(ad); err != nil {
				t.Fatal(err)
			}
		},
		"symlink to a fifo": func(t *testing.T, ad string) {
			fifo := filepath.Join(t.TempDir(), "fifo")
			if err := syscallMkfifo(fifo); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(fifo, ad); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newInsEnv(t)
			ad := filepath.Join(e.dir, "abduco")
			mk(t, ad)
			res, err := installPromptly(t, e)
			if err != nil {
				t.Fatal(err)
			}
			e.wantExe("NEW-BINARY")
			if len(res.Notes) != 1 {
				t.Fatalf("notes = %v", res.Notes)
			}
			if _, err := os.Lstat(ad); err != nil {
				t.Fatal(err)
			}
			e.wantOnly("culibox", "culibox.prev", "abduco")
		})
	}
}

func TestInstallRemovesOnlyStaleWorkDirs(t *testing.T) {
	e := newInsEnv(t)
	old := time.Now().Add(-48 * time.Hour)
	mkdir := func(name string, mtime time.Time) {
		p := filepath.Join(e.dir, name)
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(p, "release.tar.gz"), []byte("x"), 0o600)
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(".culibox-upgrade-old", old)
	mkdir(".culibox-upgrade-fresh", time.Now().Add(-time.Hour))
	mkdir(".other-upgrade-old", old) // another binary's name
	// A symlink with the work-directory name, old target and all, must stay.
	target := t.TempDir()
	os.Chtimes(target, old, old)
	os.WriteFile(filepath.Join(target, "keep"), []byte("k"), 0o600)
	if err := os.Symlink(target, filepath.Join(e.dir, ".culibox-upgrade-link")); err != nil {
		t.Fatal(err)
	}
	// An old regular file with the name, and an old probe file, stay too.
	for _, n := range []string{".culibox-upgrade-file", ".culibox-upgrade-probe-123"} {
		p := filepath.Join(e.dir, n)
		os.WriteFile(p, []byte("f"), 0o600)
		os.Chtimes(p, old, old)
	}
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco", ".culibox-upgrade-fresh", ".other-upgrade-old",
		".culibox-upgrade-link", ".culibox-upgrade-file", ".culibox-upgrade-probe-123")
	if readFile(t, filepath.Join(target, "keep")) != "k" {
		t.Fatal("the symlink target was cleaned")
	}
	logged := false
	for _, l := range e.logs {
		if strings.Contains(l, "removed the old work directory") && strings.Contains(l, ".culibox-upgrade-old") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("the removal was not logged: %v", e.logs)
	}
}

func TestInstallStaleCleanupRunsAfterRefusals(t *testing.T) {
	e := newInsEnv(t)
	old := time.Now().Add(-48 * time.Hour)
	p := filepath.Join(e.dir, ".culibox-upgrade-old")
	os.Mkdir(p, 0o700)
	os.Chtimes(p, old, old)
	in := e.installer()
	in.Release = false
	if _, err := in.Install(context.Background()); err == nil {
		t.Fatal("want a refusal")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("a refused install cleaned up")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

type cutReader struct{}

func (cutReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestReadCappedWordsWriteAndReadErrors(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader("data")), ContentLength: 4}
	err := readCapped(resp, failWriter{}, 100)
	wantNothingChanged(t, err, Download)
	if !strings.Contains(err.Error(), "could not save the download") || strings.Contains(err.Error(), "cut short") {
		t.Fatalf("write error worded as %q", err)
	}
	resp = &http.Response{Body: io.NopCloser(cutReader{}), ContentLength: 4}
	err = readCapped(resp, io.Discard, 100)
	wantNothingChanged(t, err, Download)
	if !strings.Contains(err.Error(), "cut short") {
		t.Fatalf("read error worded as %q", err)
	}
}

func TestInstallTarballWithoutAbducoStillInstalls(t *testing.T) {
	e := newInsEnv(t)
	e.tarball = buildTarball(t, reg("culibox", "NEW-BINARY"), reg("README.md", "r"))
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
	e.wantOnly("culibox", "culibox.prev")
}

func TestInstallBadTarballNothingChanged(t *testing.T) {
	e := newInsEnv(t)
	e.tarball = buildTarball(t, reg("../culibox", "evil"), reg("README.md", "r"))
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Extract)
	e.wantExe(oldBin)
	e.wantOnly("culibox")
	if len(e.execArgs) != 0 {
		t.Fatalf("exec ran: %v", e.execArgs)
	}
}

func TestInstallExistingPrevIsReplaced(t *testing.T) {
	e := newInsEnv(t)
	os.WriteFile(e.exe+".prev", []byte("OLDER"), 0o755)
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, e.exe+".prev"); got != oldBin {
		t.Fatalf(".prev = %q", got)
	}
}

func TestInstallCancelledMidDownloadLeavesNothing(t *testing.T) {
	e := newInsEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		w.Write(e.tarball[:10])
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done()
	}
	_, err := e.installer().Install(ctx)
	wantNothingChanged(t, err, Download)
	e.wantOnly("culibox")
}

func TestInstallLogsDoNotCarryBodies(t *testing.T) {
	e := newInsEnv(t)
	e.sumsHandler = func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("SECRET-BODY-TEXT\n")) }
	_, err := e.installer().Install(context.Background())
	wantNothingChanged(t, err, Checksum)
	for _, l := range e.logs {
		if strings.Contains(l, "SECRET-BODY-TEXT") {
			t.Fatalf("log carries a body: %q", l)
		}
	}
	if len(e.logs) == 0 || !strings.Contains(e.logs[len(e.logs)-1], "checksum") {
		t.Fatalf("the refusal was not logged: %v", e.logs)
	}
}

// TestInstallSeenGetsTheFreshRelease: Seen gets the fresh lookup's release before
// any refusal that depends on it (Stale, NotNewer) and on a good install; a failed
// lookup calls nothing.
func TestInstallSeenGetsTheFreshRelease(t *testing.T) {
	for name, set := range map[string]func(e *insEnv, in *Installer){
		"stale":     func(e *insEnv, in *Installer) { e.tag = "v0.63.0"; in.Want = "v0.62.0" },
		"not newer": func(e *insEnv, in *Installer) { in.Current = "v0.62.0" },
		"installed": func(e *insEnv, in *Installer) {},
	} {
		t.Run(name, func(t *testing.T) {
			e := newInsEnv(t)
			in := e.installer()
			set(e, in)
			var seen []Release
			in.Seen = func(r Release) { seen = append(seen, r) }
			in.Install(context.Background())
			if len(seen) != 1 || seen[0].Tag != e.tag || seen[0].NotesURL != "https://github.com/culiops/culibox/releases/tag/"+e.tag {
				t.Fatalf("Seen got %+v, want one call with %s", seen, e.tag)
			}
		})
	}
	e := newInsEnv(t)
	e.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	in := e.installer()
	called := false
	in.Seen = func(Release) { called = true }
	in.Install(context.Background())
	if called {
		t.Fatal("Seen was called after a failed lookup")
	}
}

// TestInstallRefusesRelativeExe: a relative Exe (exePath's fallback when the OS
// cannot say) would make the installer probe and replace a file in the working
// directory, so it is refused before any request.
func TestInstallRefusesRelativeExe(t *testing.T) {
	e := newInsEnv(t)
	t.Chdir(e.dir)
	in := e.installer()
	in.Exe = "culibox"
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Unexpected)
	if len(e.reqs) != 0 || len(e.steps) != 0 {
		t.Fatalf("requests %v steps %v", e.reqs, e.steps)
	}
	e.wantExe(oldBin)
	e.wantOnly("culibox")
}

// TestInstallExtractsTheBytesItHashed: the tarball is extracted from the file the
// download wrote and hashed, not re-opened by its path: a file renamed over that
// path after the hash (here during Verify) is never read.
func TestInstallExtractsTheBytesItHashed(t *testing.T) {
	e := newInsEnv(t)
	evil := buildTarball(t, releaseEnts("EVIL-BINARY", "EVIL-ABDUCO")...)
	e.verifyFn = func(ctx context.Context, tag, digest string) error {
		m, _ := filepath.Glob(filepath.Join(e.dir, ".culibox-upgrade-*", "release.tar.gz"))
		if len(m) != 1 {
			return fmt.Errorf("work tarball: %v", m)
		}
		swap := m[0] + ".swap"
		if err := os.WriteFile(swap, evil, 0o600); err != nil {
			return err
		}
		return os.Rename(swap, m[0])
	}
	if _, err := e.installer().Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
	if b := readFile(t, filepath.Join(e.dir, "abduco")); b != "NEW-ABDUCO" {
		t.Fatalf("abduco = %q", b)
	}
}

// TestInstallDownloadErrorKeepsItsCause: a failed download through a redirect to a
// long signed URL reports the cause, not a URL cut at the message bound.
func TestInstallDownloadErrorKeepsItsCause(t *testing.T) {
	e := newInsEnv(t)
	long := "https://release-assets.githubusercontent.com/github-production-release-asset/1/2?X-Amz-Signature=" + strings.Repeat("ab", 200)
	e.tarballHandler = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, long, http.StatusFound) }
	in := e.installer()
	in.Client.Transport = failHostTransport{host: "release-assets.githubusercontent.com", next: in.Client.Transport}
	_, err := in.Install(context.Background())
	wantNothingChanged(t, err, Download)
	if msg := err.Error(); msg != "download: the download failed: connection reset by peer" {
		t.Fatalf("err = %q", msg)
	}
	e.wantOnly("culibox")
}

// failHostTransport fails every request to host with "connection reset by peer".
type failHostTransport struct {
	host string
	next http.RoundTripper
}

func (f failHostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == f.host {
		return nil, errors.New("connection reset by peer")
	}
	return f.next.RoundTrip(r)
}

// TestInstallAbducoUnreadableNote: a regular <dir>/abduco that cannot be read is
// left alone, and the note says it could not be read, not that it is not a
// regular file.
func TestInstallAbducoUnreadableNote(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	e := newInsEnv(t)
	ad := filepath.Join(e.dir, "abduco")
	if err := os.WriteFile(ad, []byte("OLD-ABDUCO"), 0o000); err != nil {
		t.Fatal(err)
	}
	res, err := e.installer().Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e.wantExe("NEW-BINARY")
	if len(res.Notes) != 1 || !strings.HasPrefix(res.Notes[0], "could not read "+ad+", so the bundled abduco was not installed: ") ||
		!strings.Contains(res.Notes[0], "permission denied") {
		t.Fatalf("notes = %q", res.Notes)
	}
	os.Chmod(ad, 0o600)
	if b := readFile(t, ad); b != "OLD-ABDUCO" {
		t.Fatalf("abduco = %q", b)
	}
	e.wantOnly("culibox", "culibox.prev", "abduco")
}
