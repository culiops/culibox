package toolstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/progcheck"
)

const (
	factsTime = 60 * time.Second // one docker call about the image
	// maxFactsAsked bounds one ask, and so the docker command line: a download
	// decides how many names there are.
	maxFactsAsked = 1000
	// maxFactsKept bounds the answers kept for one image, for the same reason.
	maxFactsKept = 20000

	factsHeader = "CULIBOX-TOOL-FACTS"
)

// factsPathRE is what a path must look like to be asked about. It comes from a
// downloaded file (a script's first line, a program's loader).
var factsPathRE = regexp.MustCompile(`^/[A-Za-z0-9._/+-]{1,255}$`)

// factsScript answers yes or no for each of its arguments, one line each, in
// their order: a path is asked as it stands, a name in each folder of the image's
// PATH. It never uses command -v, which says yes to the shell's own words
// ("read", "if") and, for a path, to a file that cannot run. Its text is fixed:
// what is asked arrives as arguments only.
const factsScript = `set -f
IFS=:
echo ` + factsHeader + `
for a do
  r=no
  case $a in
  /*) if [ -f "$a" ] && [ -x "$a" ]; then r=yes; fi ;;
  *) for d in $PATH; do
       if [ -f "$d/$a" ] && [ -x "$d/$a" ]; then r=yes; break; fi
     done ;;
  esac
  echo "$r"
done
`

// librariesScript lists what the image's dynamic loader knows. It needs no
// root. The path is fixed because an image's PATH may leave /sbin out, and the
// locale because the count line is read.
const librariesScript = `echo ` + factsHeader + `
LC_ALL=C exec /sbin/ldconfig -p
`

// librariesCountRE is the first line ldconfig -p prints.
var librariesCountRE = regexp.MustCompile(`^([0-9]{1,6}) libs found in cache `)

// ImageFacts answers what the box image has. Answers are kept per image ID, so
// an image that was rebuilt is asked again. Safe for concurrent use: a second
// caller waits for the running probe and then shares its answers.
type ImageFacts struct {
	docker   dockerCLI
	instance string // this CuliBox, for the probe container's label
	imageID  func() (string, error)

	mu   sync.Mutex
	id   string // the image the answers below are about
	arch Arch
	has  map[string]bool // by program name or absolute path, which never look alike
	libs map[string]bool // the image's shared libraries, nil until asked
}

// NewImageFacts answers for the box image p names. instance is this CuliBox's.
func NewImageFacts(p bundle.ImageProber, run Exec, instance string) *ImageFacts {
	return &ImageFacts{docker: dockerCLI{bin: p.Docker, args: p.Args, exec: run}, instance: instance, imageID: p.ImageID}
}

// ImageID is the content ID of the box image as it is now.
func (f *ImageFacts) ImageID() (string, error) {
	id, err := f.imageID()
	if err != nil {
		return "", err
	}
	if !imageIDRE.MatchString(id) {
		return "", fmt.Errorf("toolstore: unexpected image ID %q", id)
	}
	return id, nil
}

// current drops what is kept about another image and returns the image ID.
// Callers hold f.mu.
func (f *ImageFacts) current() (string, error) {
	id, err := f.ImageID()
	if err != nil {
		return "", err
	}
	if id != f.id {
		f.id, f.arch, f.has, f.libs = id, "", map[string]bool{}, nil
	}
	return id, nil
}

// Arch is the processor the box image is built for.
func (f *ImageFacts) Arch() (Arch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.current()
	if err != nil {
		return "", err
	}
	if f.arch != "" {
		return f.arch, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), factsTime)
	defer cancel()
	out, err := f.docker.output(ctx, []string{"image", "inspect", "--format", "{{.Architecture}}", id}, 1<<10)
	if err != nil {
		return "", fmt.Errorf("toolstore: reading the box image's processor: %w", err)
	}
	a := Arch(strings.TrimSpace(string(out)))
	if !ValidArch(a) {
		return "", fmt.Errorf("toolstore: the box image is for the processor %q", a)
	}
	f.arch = a
	return a, nil
}

// Has says for each program name whether the image has a program of that name on
// its PATH. A name that is no program name is answered no and never reaches
// docker: it comes from a downloaded file.
func (f *ImageFacts) Has(programs []string) (map[string]bool, error) {
	return f.ask(programs, ValidProgramName)
}

// HasPaths says for each absolute path whether the image has a program there. A
// path of another shape is answered no and never reaches docker.
func (f *ImageFacts) HasPaths(paths []string) (map[string]bool, error) {
	return f.ask(paths, factsPathRE.MatchString)
}

func (f *ImageFacts) ask(words []string, valid func(string) bool) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.current()
	if err != nil {
		return nil, err
	}
	got := make(map[string]bool, len(words))
	var unknown []string
	for _, w := range words {
		if _, seen := got[w]; seen {
			continue
		}
		// The rule comes before the kept answers: those of Has and HasPaths are
		// in one map, and a word of the other kind must not find its answer there.
		if !valid(w) {
			got[w] = false
			continue
		}
		yes, known := f.has[w]
		got[w] = yes
		if !known {
			unknown = append(unknown, w)
		}
	}
	if len(unknown) == 0 {
		return got, nil
	}
	if len(unknown) > maxFactsAsked {
		return nil, fmt.Errorf("toolstore: %d programs to look for in the box image, at most %d", len(unknown), maxFactsAsked)
	}
	answers, err := f.probe(id, unknown)
	if err != nil {
		return nil, fmt.Errorf("toolstore: asking the box image: %w", err)
	}
	if len(f.has)+len(unknown) > maxFactsKept {
		f.has = map[string]bool{}
	}
	for i, w := range unknown {
		f.has[w], got[w] = answers[i], answers[i]
	}
	return got, nil
}

// Libraries is the names of the shared libraries the image's loader finds. The
// caller gets its own copy.
func (f *ImageFacts) Libraries() (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.current()
	if err != nil {
		return nil, err
	}
	if f.libs == nil {
		out, err := f.run(id, librariesScript, nil, maxListBytes)
		if err == nil {
			f.libs, err = parseLibraries(string(out))
		}
		if err != nil {
			return nil, fmt.Errorf("toolstore: asking the box image for its libraries: %w", err)
		}
	}
	return maps.Clone(f.libs), nil
}

// parseLibraries reads the header and then what ldconfig -p prints: a count and
// that many lines of a tab, a name, its kind and its file. A list that does not
// add up, or an empty one, is not believed: every program would then lack its
// libraries.
func parseLibraries(out string) (map[string]bool, error) {
	lines := strings.Split(out, "\n")
	if len(lines) < 2 || lines[0] != factsHeader {
		return nil, errors.New("unexpected first line")
	}
	m := librariesCountRE.FindStringSubmatch(lines[1])
	if m == nil {
		return nil, errors.New("no count of libraries")
	}
	want, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, err
	}
	libs, n := map[string]bool{}, 0
	for _, l := range lines[2:] {
		entry, indented := strings.CutPrefix(l, "\t")
		name, rest, ok := strings.Cut(entry, " (")
		if !indented || !ok || !strings.Contains(rest, ") => ") {
			continue
		}
		n++
		if progcheck.ValidLibrary(name) {
			libs[name] = true
		}
	}
	if want == 0 || n != want {
		return nil, fmt.Errorf("%d libraries listed, %d expected", n, want)
	}
	return libs, nil
}

// probe returns the image's answer for each word.
func (f *ImageFacts) probe(imageID string, words []string) ([]bool, error) {
	// "yes" and its newline is the longest answer.
	out, err := f.run(imageID, factsScript, words, len(factsHeader)+1+4*len(words))
	if err != nil {
		return nil, err
	}
	return parseFacts(string(out), len(words))
}

// run runs one of the fixed scripts in one container from the exact image, with
// no network and no mount, and returns what it says, at most limit bytes. The
// container ends by itself and --rm removes it; one that never started is
// Sweep's, which finds it by its name and labels.
func (f *ImageFacts) run(imageID, script string, words []string, limit int) ([]byte, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	job := "probe-" + hex.EncodeToString(b[:])
	args := []string{"run", "--rm", "--init", "--pull=never", "--log-driver", "none"}
	args = append(args, identityArgs(containerName(job), job, f.instance)...)
	args = append(args, "--network", "none")
	args = append(args, installHardening()...)
	args = append(args, "--entrypoint", "sh", imageID, "-c", script, "sh")
	args = append(args, words...)
	ctx, cancel := context.WithTimeout(context.Background(), factsTime)
	defer cancel()
	return f.docker.output(ctx, args, limit)
}

// parseFacts reads the probe's output: the header, then exactly n lines of yes
// or no. Anything else means something other than the script spoke, and then no
// line is believed.
func parseFacts(out string, n int) ([]bool, error) {
	lines := strings.Split(out, "\n")
	if lines[0] != factsHeader {
		return nil, errors.New("unexpected first line")
	}
	// The last line ends in a newline, so Split leaves one empty string after it.
	if len(lines) != n+2 || lines[n+1] != "" {
		return nil, fmt.Errorf("%d answers expected", n)
	}
	answers := make([]bool, n)
	for i, l := range lines[1 : n+1] {
		if !slices.Contains([]string{"yes", "no"}, l) {
			return nil, fmt.Errorf("unexpected answer %q", l)
		}
		answers[i] = l == "yes"
	}
	return answers, nil
}
