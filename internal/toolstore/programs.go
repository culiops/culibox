package toolstore

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/progcheck"
)

// programsBoxDir is where a box sees the store: one folder per version, at
// <entry>/<vid> below it.
const programsBoxDir = "/opt/culibox-tools"

// maxTreeNames is how much of a tool's tree is looked through for a library it
// carries itself: as many names as a tool may have files. A variable for the
// tests.
var maxTreeNames = DefaultLimits().Files

// maxLinkedNames is how many loader and library names one check keeps, over all
// programs: a download decides how many programs there are and what each names.
// A few megabytes of them at most. A variable for the tests.
var maxLinkedNames = 20000

// ProgramFact is one reason a program will not start in a box. Exactly one of
// the last three is set.
type ProgramFact struct {
	Program string
	Path    string // its file below files/, as the download names it: escape it
	Refuse  string // CodeOtherArch or CodeOtherSystem: it can never run there
	Interp  string // the interpreter it needs and the box lacks; the file's own text
	Library string // the shared library it needs and the box lacks
}

// Facts says what the box image has. An answer holds every name asked for;
// what the image cannot have (text that is no name or no path) is false.
type Facts interface {
	Has(programs []string) (map[string]bool, error)
	HasPaths(paths []string) (map[string]bool, error)
	Libraries() (map[string]bool, error)
}

// CheckPrograms says which of the tool's programs will not start in the box
// image, in their order; a program with nothing against it gives no fact. rel
// is the imported tree, the folder that holds files/. It reads each file's first
// bytes and the tables that name what a program links to, and never runs one. A
// program that is not there or has a bad name is a Refusal.
//
// Only a file's own bytes refuse it. When the image cannot be asked, what it
// lacks is left out and logged.
func CheckPrograms(root *os.Root, rel string, programs []Program, arch string, facts Facts) ([]ProgramFact, error) {
	// An unknown processor would refuse every program, for a reason that is
	// not the tool's.
	if !ValidArch(Arch(arch)) {
		return nil, fmt.Errorf("toolstore: unknown processor %q", arch)
	}
	// A root of its own: a link that leaves files/ is an error in it.
	files, err := root.OpenRoot(path.Join(rel, filesDir))
	if err != nil {
		return nil, fmt.Errorf("toolstore: open the tool's files: %w", programFileError(err))
	}
	defer files.Close()

	found := make([]ProgramFact, len(programs))
	heads := make([]progcheck.Head, len(programs))
	links := make([]linkage, len(programs))
	// Once a program's names no longer fit, it and every one after it get no
	// library fact.
	kept, full := 0, false
	for i, p := range programs {
		if !ValidProgramName(p.Name) {
			return nil, &Refusal{Code: CodeBadName, Detail: fmt.Sprintf("the program name %q", p.Name)}
		}
		if heads[i], err = programHead(files, p.Path); err != nil {
			return nil, err
		}
		found[i] = ProgramFact{Program: p.Name, Path: p.Path, Refuse: heads[i].Refusal(arch)}
		if heads[i].Kind == progcheck.ELF && found[i].Refuse == "" && !full {
			l, err := programLinks(files, p.Path)
			if err != nil {
				return nil, err
			}
			n := len(l.libs)
			if l.loader != "" {
				n++
			}
			if full = n > maxLinkedNames-kept; !full {
				kept += n
				links[i] = l
			}
		}
	}

	// The interpreters and loaders to ask the image for, with the programs that
	// need each.
	names, paths := map[string][]int{}, map[string][]int{}
	for i, h := range heads {
		if l := links[i].loader; l != "" && !programInTree(files, l, arch) {
			paths[l] = append(paths[l], i)
		}
		switch {
		case h.Kind != progcheck.Script:
		case h.ViaEnv:
			names[h.Interp] = append(names[h.Interp], i)
		case !path.IsAbs(h.Interp):
			// Linux looks for it in the folder the agent happens to be in.
			found[i].Interp = h.Interp
		case !programInTree(files, h.Interp, arch):
			paths[h.Interp] = append(paths[h.Interp], i)
		}
	}
	ask := func(has func([]string) (map[string]bool, error), want map[string][]int) error {
		if len(want) == 0 {
			return nil
		}
		have, err := has(slices.Sorted(maps.Keys(want)))
		if err != nil {
			return err
		}
		for word, needs := range want {
			for _, i := range needs {
				switch {
				case have[word]:
				case heads[i].Kind == progcheck.ELF:
					found[i].Library = word // its loader
				default:
					found[i].Interp = word
				}
			}
		}
		return nil
	}
	nameErr, pathErr := ask(facts.Has, names), ask(facts.HasPaths, paths)
	var fullErr error
	if full {
		fullErr = fmt.Errorf("the programs name more than %d libraries and loaders; the rest are not checked", maxLinkedNames)
	}
	libErr := errors.Join(fullErr, missingLibraries(files, links, facts, found))
	if nameErr != nil || pathErr != nil || libErr != nil {
		// Quoted, so docker's own output stays on this line.
		log.Printf("toolstore: could not check what the programs need (interpreters by name: %q, by path: %q, libraries: %q); a missing one is not shown",
			fmt.Sprint(nameErr), fmt.Sprint(pathErr), fmt.Sprint(libErr))
	}

	// A name the image lacks may be another program of this tool. That one
	// counts only once it is known to start itself, so begin with those that do
	// and clear the scripts that run through them, then the scripts that run
	// through these. Two that need each other are never reached.
	var starts []int
	for i, f := range found {
		if f.starts() {
			starts = append(starts, i)
		}
	}
	for len(starts) > 0 {
		name := programs[starts[0]].Name
		starts = starts[1:]
		for _, i := range names[name] {
			// Of two files with one name only one is added, so a script that
			// runs through its own name would run through itself.
			if found[i].Interp != "" && programs[i].Name != name {
				found[i].Interp = ""
				starts = append(starts, i)
			}
		}
		delete(names, name)
	}
	return slices.DeleteFunc(found, ProgramFact.starts), nil
}

// starts reports whether nothing is known against the program.
func (f ProgramFact) starts() bool { return f.Refuse == "" && f.Interp == "" && f.Library == "" }

// linkage is what one program links to.
type linkage struct {
	loader string
	libs   []string
}

// missingLibraries gives each program in found the first library it needs that
// is neither in the image nor in the tool itself. A program that already lacks
// its loader keeps that: it comes first.
func missingLibraries(files *os.Root, links []linkage, facts Facts, found []ProgramFact) error {
	wanted := map[string]bool{}
	for i, l := range links {
		if found[i].Library == "" {
			for _, lib := range l.libs {
				wanted[lib] = true
			}
		}
	}
	if err := dropCarried(files, wanted); err != nil {
		return err
	}
	if len(wanted) == 0 {
		return nil
	}
	image, err := facts.Libraries()
	if err != nil {
		return err
	}
	for i, l := range links {
		if found[i].Library != "" {
			continue
		}
		if at := slices.IndexFunc(l.libs, func(lib string) bool { return wanted[lib] && !image[lib] }); at >= 0 {
			found[i].Library = l.libs[at]
		}
	}
	return nil
}

// dropCarried takes out of wanted every name that a file or a link anywhere in
// the tool has: a tool may bring its own libraries. No link is followed.
func dropCarried(files *os.Root, wanted map[string]bool) error {
	if len(wanted) == 0 {
		return nil
	}
	seen := 0
	// The walk puts the file's path, the download's own text, into an error
	// that comes from here, so this one only stops it.
	stop := errors.New("stop")
	err := walk(files, "", nil, func(_ *os.Root, name string, typ fs.FileMode) error {
		if seen++; seen > maxTreeNames {
			return stop
		}
		if !typ.IsDir() {
			delete(wanted, name)
		}
		if len(wanted) == 0 {
			return stop
		}
		return nil
	})
	if seen > maxTreeNames {
		return fmt.Errorf("the tool holds more than %d files", maxTreeNames)
	}
	if err != nil && !errors.Is(err, stop) {
		return fmt.Errorf("looking through the tool's files: %w", programFileError(err))
	}
	return nil
}

// programFileError is err without the path a file error carries: that text
// comes from the download, and an error ends in a log.
func programFileError(err error) error {
	var pe *fs.PathError
	for errors.As(err, &pe) {
		err = pe.Err
	}
	return err
}

// programLinks reads what the program, a regular file, links to. A file that
// cannot be told gives nothing.
func programLinks(files *os.Root, name string) (linkage, error) {
	f, err := files.Open(name)
	if err != nil {
		return linkage{}, fmt.Errorf("toolstore: open the program %q: %w", name, programFileError(err))
	}
	defer f.Close()
	loader, libs, _ := progcheck.Linked(f)
	return linkage{loader, libs}, nil
}

// programHead reads the start of one program of the tool. It looks before it
// opens: opening a FIFO would wait.
func programHead(files *os.Root, name string) (progcheck.Head, error) {
	fi, err := files.Stat(name)
	if err != nil {
		return progcheck.Head{}, &Refusal{Code: CodeNoProgram, Detail: fmt.Sprintf("%q: %v", name, programFileError(err))}
	}
	if !fi.Mode().IsRegular() {
		return progcheck.Head{}, &Refusal{Code: CodeNoProgram, Detail: fmt.Sprintf("%q is not a file", name)}
	}
	f, err := files.Open(name)
	if err != nil {
		return progcheck.Head{}, fmt.Errorf("toolstore: open the program %q: %w", name, programFileError(err))
	}
	defer f.Close()
	h, err := progcheck.Read(f)
	if err != nil {
		return progcheck.Head{}, fmt.Errorf("toolstore: read the program %q: %w", name, programFileError(err))
	}
	return h, nil
}

// programInTree reports whether interp, an absolute path in a box, is a file of
// this tool that can run on arch. The entry and version in the path are not
// compared with the tool's own: a check runs before the tool has a name. So it
// accepts any version id, also an old one that is not mounted, and a path of
// another tool. That can hide a missing interpreter, and nothing more.
func programInTree(files *os.Root, interp, arch string) bool {
	rest, ok := strings.CutPrefix(interp, programsBoxDir+"/")
	if !ok {
		return false
	}
	parts := strings.SplitN(rest, "/", 4)
	if len(parts) != 4 || !ValidName(parts[0]) || !ValidVid(parts[1]) || parts[2] != filesDir {
		return false
	}
	fi, err := files.Stat(parts[3])
	if err != nil || fi.Mode().Perm()&0o111 == 0 {
		return false
	}
	h, err := programHead(files, parts[3])
	return err == nil && h.Refusal(arch) == ""
}
