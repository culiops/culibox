// Package leftover finds where a variable is still given a value in the person's
// shell startup files or a project's .env files: an old copy of a key that
// CuliBox now holds. It only reads, and nothing it returns holds a value.
//
// It reads lines, not shell: what a file sets by way of a command, a loop or a
// variable in a path is not seen.
package leftover

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/awshost"
)

const (
	maxSize  = 1 << 20 // of one file
	maxFiles = 64
	maxFound = 200
	maxDepth = 2 // loads followed from a startup file
	// maxLoads bounds the distinct paths that source lines name. One that names
	// no file is not one of maxFiles, and a project's file can hold any number.
	maxLoads = 1024
	maxPath  = 4096 // longer names no file: it is only what a line says
)

// Finding is one line that gives a variable a value. It never holds the value.
type Finding struct {
	Name string `json:"name"` // the variable
	File string `json:"file"` // for people, ~ for home
	Path string `json:"path"` // the full path, for Copy
	Line int    `json:"line"`
}

// Result is what Find saw. Its lists are never null.
type Result struct {
	Found  []Finding `json:"found"`
	Server []string  `json:"server"` // names set in CuliBox's own environment
	Unread []string  `json:"unread"`
	Capped bool      `json:"capped"` // more files or findings than a limit
}

// Options says where to look. A Home or Project that is not an absolute path is
// not looked in: it would mean the daemon's own working folder.
type Options struct {
	Home, Project string
	// NoAnswer is a folder whose disk gave no answer: nothing at or under it is
	// opened, so that the call ends, and it is named in Unread.
	NoAnswer string
	Getenv   func(string) string
}

type syntax int

const (
	shSyntax syntax = iota
	fishSyntax
	fishVars // fish's file of universal variables
	envdSyntax
	dotenvSyntax // the project's .env: one assignment a line, spaces allowed round "="
)

// file is one file to read. base is the folder a relative load starts from: the
// shell's working folder, which is home for a startup file.
type file struct {
	path, base string
	syntax     syntax
}

type finder struct {
	o     Options
	names map[string]bool
	res   Result
	seen  []os.FileInfo // every file taken, so that each is read once
	files int
	next  []file          // loaded by the files of the level being read
	loads map[string]bool // every path a source line named
}

// Find reports where each of names is given a value. With no names it opens
// nothing.
//
// "Not found" does not promise that no copy is left. Not seen are:
//   - an assignment or a load that follows, on the same line, a "{", a "(", a
//     case pattern, a single | or &, or fish's "and" or "or";
//   - an assignment made by env, readonly, or declare without -x;
//   - "NAME: value" in a .env;
//   - a file loaded by a path with a variable other than HOME, or by direnv's
//     own dotenv and source_env;
//   - fish and environment.d files under an XDG_CONFIG_HOME other than
//     ~/.config.
//
// The names are the caller's: the web route passes the variables of a project's
// ticked tokens, not those of a GitHub owner's token.
//
// It can also name a line that sets nothing: each line is read on its own, so
// one inside a heredoc or a string over several lines is taken for code.
func Find(names []string, o Options) Result {
	f := &finder{o: o, names: map[string]bool{}, loads: map[string]bool{}, res: Result{Found: []Finding{}, Server: []string{}, Unread: []string{}}}
	for _, n := range names {
		if f.names[n] {
			continue
		}
		f.names[n] = true
		if o.Getenv != nil && o.Getenv(n) != "" {
			f.res.Server = append(f.res.Server, n)
		}
	}
	if len(f.names) == 0 {
		return f.res
	}
	if o.NoAnswer != "" {
		f.unread(o.NoAnswer)
	}
	f.startupFiles()
	// A level at a time, so that a file is read at its nearest distance from a
	// startup file.
	for depth := 1; depth <= maxDepth; depth++ {
		level := f.next
		f.next = nil
		for _, l := range level {
			f.read(l)
		}
	}
	return f.res
}

// startupFiles reads what the shells and the project load by themselves.
func (f *finder) startupFiles() {
	if home := f.o.Home; filepath.IsAbs(home) {
		zsh := []string{".zshenv", ".zprofile", ".zshrc", ".zlogin"}
		for _, n := range append([]string{".profile", ".bash_profile", ".bash_login", ".bashrc"}, zsh...) {
			f.read(file{filepath.Join(home, n), home, shSyntax})
		}
		if f.o.Getenv != nil {
			if dir := f.o.Getenv("ZDOTDIR"); filepath.IsAbs(dir) {
				for _, n := range zsh {
					f.read(file{filepath.Join(dir, n), home, shSyntax})
				}
			}
		}
		fish := filepath.Join(home, ".config", "fish")
		f.read(file{filepath.Join(fish, "config.fish"), home, fishSyntax})
		for _, p := range f.list(filepath.Join(fish, "conf.d"), ".fish") {
			f.read(file{p, home, fishSyntax})
		}
		f.read(file{filepath.Join(fish, "fish_variables"), home, fishVars})
		for _, p := range f.list(filepath.Join(home, ".config", "environment.d"), ".conf") {
			f.read(file{p, home, envdSyntax})
		}
	}
	if dir := f.o.Project; filepath.IsAbs(dir) {
		for _, n := range []string{".env", ".env.local"} {
			f.read(file{filepath.Join(dir, n), dir, dotenvSyntax})
		}
		f.read(file{filepath.Join(dir, ".envrc"), dir, shSyntax})
	}
}

// list is the files of dir that end in suffix, by name. A hidden one is not
// loaded by what reads these folders.
func (f *finder) list(dir, suffix string) []string {
	if f.noAnswer(dir) {
		return nil
	}
	// O_NONBLOCK: a pipe put where the folder belongs must not hold the request.
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if !missing(err) {
			f.unread(dir)
		}
		return nil
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		f.unread(dir)
	}
	var out []string
	for _, e := range entries {
		if n := e.Name(); !strings.HasPrefix(n, ".") && strings.HasSuffix(n, suffix) {
			out = append(out, filepath.Join(dir, n))
		}
	}
	slices.Sort(out)
	return out
}

// noAnswer says that path lies in Options.NoAnswer, by its name alone: a look
// at the disk is what must not happen. A link that leads there from elsewhere is
// not seen.
func (f *finder) noAnswer(path string) bool {
	dir := strings.TrimRight(f.o.NoAnswer, "/")
	if f.o.NoAnswer == "" {
		return false
	}
	return slices.ContainsFunc([]string{path, filepath.Clean(path)}, func(p string) bool {
		return p == dir || strings.HasPrefix(p, dir+"/")
	})
}

// missing says there is no file of that name. A name too long to be one is such
// a name too, and is not repeated in the answer.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG)
}

func (f *finder) unread(path string) {
	if s := f.short(path); !slices.Contains(f.res.Unread, s) {
		f.res.Unread = append(f.res.Unread, s)
	}
}

// short is path as a person reads it, with ~ for home.
func (f *finder) short(path string) string {
	if home := strings.TrimRight(f.o.Home, "/"); home != "" {
		if rest, ok := strings.CutPrefix(path, home+"/"); ok {
			return "~/" + rest
		}
	}
	return path
}

// read takes one file, unless it was taken before or the limit is reached.
func (f *finder) read(l file) {
	if f.noAnswer(l.path) {
		return // the folder is named already
	}
	info, err := os.Stat(l.path)
	if err != nil && missing(err) {
		return
	}
	if err == nil && slices.ContainsFunc(f.seen, func(was os.FileInfo) bool { return os.SameFile(was, info) }) {
		return
	}
	if f.files == maxFiles {
		f.res.Capped = true
		return
	}
	f.files++
	if err != nil {
		f.unread(l.path)
		return
	}
	f.seen = append(f.seen, info)
	data, ok := content(l.path)
	if !ok {
		f.unread(l.path)
		return
	}
	f.scan(l, strings.TrimPrefix(string(data), "\ufeff"))
}

// content is the bytes of a plain file of at most maxSize. OpenRegular never
// waits on a pipe and refuses a device or a folder.
func content(path string) ([]byte, bool) {
	fh, err := awshost.OpenRegular(path)
	if err != nil {
		return nil, false
	}
	defer fh.Close()
	if info, err := fh.Stat(); err != nil || info.Size() > maxSize {
		return nil, false
	}
	// The size is checked again on what was read: a file can grow.
	data, err := io.ReadAll(io.LimitReader(fh, maxSize+1))
	return data, err == nil && len(data) <= maxSize
}

func (f *finder) scan(l file, text string) {
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n++
		switch {
		case l.syntax == fishVars:
			if name, ok := universal(line); ok {
				f.found(name, l.path, n)
			}
		case l.syntax == envdSyntax && strings.HasPrefix(strings.TrimSpace(line), ";"):
			// A comment in environment.d, not the end of a command.
		case l.syntax == dotenvSyntax:
			f.dotenvLine(l, n, line)
		default:
			f.line(l, n, line)
		}
	}
}

func (f *finder) found(name, path string, line int) {
	if !f.names[name] {
		return
	}
	hit := Finding{Name: name, File: f.short(path), Path: path, Line: line}
	switch {
	case slices.Contains(f.res.Found, hit):
	case len(f.res.Found) == maxFound:
		f.res.Capped = true
	default:
		f.res.Found = append(f.res.Found, hit)
	}
}

// universal is the variable a line of fish_variables gives a value:
// SETUVAR [--flag]... NAME:value, where \x1d stands for an empty list.
func universal(line string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(line, "SETUVAR ")
	for ok && strings.HasPrefix(rest, "--") {
		_, rest, ok = strings.Cut(rest, " ")
	}
	name, value, cut := strings.Cut(rest, ":")
	value = strings.TrimRight(value, "\r")
	return name, ok && cut && value != "" && value != `\x1d`
}

var spacedAssignment = regexp.MustCompile(`^([ \t]*(?:export[ \t]+)?[A-Za-z_][A-Za-z0-9_]*)[ \t]*=([ \t]*)`)

// joinAssignment takes away the spaces round the "=" of a .env line, which what
// reads such a file accepts, so that it reads as a shell assignment.
func joinAssignment(line string) string {
	m := spacedAssignment.FindStringSubmatch(line)
	if m == nil {
		return line
	}
	rest := line[len(m[0]):]
	if m[2] != "" && strings.HasPrefix(rest, "#") {
		rest = " " + rest // a comment after an empty value, not the value
	}
	return m[1] + "=" + rest
}

// word is one word of a line, or an operator.
type word struct {
	raw  string // as written
	text string // quotes and escapes taken away
	open bool   // a quote is not closed on this line
	sep  bool   // ; && || : a command starts after it
	stop bool   // | & : the words of a command end here
}

func (w word) operator() bool { return w.sep || w.stop }

// words splits a line. A # that starts a word starts a comment.
func words(line string) []word {
	var out []word
	for i := 0; i < len(line); {
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '#':
			return out
		case c == ';':
			out = append(out, word{sep: true})
			i++
		case c == '&' || c == '|':
			if i+1 < len(line) && line[i+1] == c {
				out = append(out, word{sep: true})
				i += 2
			} else {
				out = append(out, word{stop: true})
				i++
			}
		default:
			w := oneWord(line[i:])
			out = append(out, w)
			i += len(w.raw)
		}
	}
	return out
}

// oneWord is the word s starts with.
func oneWord(s string) word {
	var text strings.Builder
	var quote byte
	i := 0
loop:
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '"' && c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\'):
			i++
			text.WriteByte(s[i])
		case quote != 0:
			text.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '\\' && i+1 < len(s):
			i++
			text.WriteByte(s[i])
		case strings.IndexByte(" \t\r;&|", c) >= 0:
			break loop
		default:
			text.WriteByte(c)
		}
	}
	return word{raw: s[:i], text: text.String(), open: quote != 0}
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// line takes the assignments and the loads of one line of a shell file.
func (f *finder) line(l file, n int, line string) {
	ws := words(line)
	start := true // the next word is where a command starts
	for i, w := range ws {
		switch {
		case w.sep:
			start = true
			continue
		case !start || w.stop:
			start = false
			continue
		case w.raw == "then" || w.raw == "do" || w.raw == "else":
			continue
		case assignment.MatchString(w.raw):
			f.assign(l, n, w)
			continue // another may follow on the same command
		}
		start = false
		args := ws[i+1:]
		if end := slices.IndexFunc(args, word.operator); end >= 0 {
			args = args[:end]
		}
		switch w.raw {
		case "source", ".":
			if len(args) > 0 {
				f.load(l, args[0].text)
			}
		case "export":
			for _, a := range args {
				f.assign(l, n, a)
			}
		case "declare", "typeset":
			exported := false
			for _, a := range args {
				if strings.HasPrefix(a.text, "-") {
					exported = exported || strings.Contains(a.text, "x")
				} else if exported {
					f.assign(l, n, a)
				}
			}
		case "set":
			if l.syntax == fishSyntax {
				f.fishSet(l, n, args)
			}
		}
	}
}

// assign takes a NAME=value word.
func (f *finder) assign(l file, n int, w word) {
	name, value, ok := strings.Cut(w.text, "=")
	if ok && gives(name, word{text: value, open: w.open}) {
		f.found(name, l.path, n)
	}
}

// gives reports whether value gives name something: not nothing, and not only
// what name already holds, with or without an empty default.
func gives(name string, value word) bool {
	return value.open || !slices.Contains([]string{"", "$" + name, "${" + name + "}", "${" + name + ":-}", "${" + name + "-}"}, value.text)
}

// dotenvLine takes one line of a .env: one assignment, or after export several.
// What reads such a file does not split a line into commands, so a ";" or "&&"
// is part of the value. A load is taken as in a shell file, which may be what
// reads it.
func (f *finder) dotenvLine(l file, n int, line string) {
	line = strings.TrimLeft(joinAssignment(line), " \t\r")
	first := oneWord(line)
	rest := line[len(first.raw):]
	args := words(rest)
	if end := slices.IndexFunc(args, word.operator); end >= 0 {
		args = args[:end]
	}
	switch {
	case first.raw == "source" || first.raw == ".":
		if len(args) > 0 {
			f.load(l, args[0].text)
		}
	case first.raw == "export":
		for _, a := range args {
			f.assign(l, n, a)
		}
	case assignment.MatchString(first.raw):
		name, value, _ := strings.Cut(first.text, "=")
		// oneWord stops where a shell would end the command; the value goes on.
		goesOn := rest != "" && strings.IndexByte(";&|", rest[0]) >= 0
		if goesOn || gives(name, word{text: value, open: first.open}) {
			f.found(name, l.path, n)
		}
	}
}

// fishSet takes the words after fish's set: flags, the name, the values.
func (f *finder) fishSet(l file, n int, args []word) {
	for len(args) > 0 && strings.HasPrefix(args[0].text, "-") {
		// Erase, query, show and list names set nothing.
		switch flag := args[0].text; {
		case flag == "--erase", flag == "--query", flag == "--show", flag == "--names",
			!strings.HasPrefix(flag, "--") && strings.ContainsAny(flag, "eqSn"):
			return
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	name := args[0].text
	if slices.ContainsFunc(args[1:], func(v word) bool { return gives(name, v) }) {
		f.found(name, l.path, n)
	}
}

var homeVar = regexp.MustCompile(`\$(\{HOME\}|HOME\b)`)

// load queues the file a source line names. Only ~ and HOME are expanded: a path
// that needs anything else names no file here.
func (f *finder) load(from file, path string) {
	if home := f.o.Home; filepath.IsAbs(home) {
		if path == "~" || strings.HasPrefix(path, "~/") {
			path = home + path[1:]
		}
		path = homeVar.ReplaceAllLiteralString(path, home)
	}
	if path == "" || strings.HasPrefix(path, "~") || strings.HasPrefix(path, "$") {
		return
	}
	if !filepath.IsAbs(path) {
		// Not filepath.Join: it takes ".." away by the letters, which after a
		// link names another file than the shell opens.
		path = from.base + "/" + strings.TrimPrefix(path, "./")
	}
	if len(path) > maxPath {
		return
	}
	if f.loads[path] {
		return
	}
	if len(f.loads) == maxLoads {
		f.res.Capped = true
		return
	}
	f.loads[path] = true
	syn := shSyntax
	if from.syntax == fishSyntax || strings.HasSuffix(path, ".fish") {
		syn = fishSyntax
	}
	f.next = append(f.next, file{path, from.base, syn})
}
