package toolstore

import (
	"archive/tar"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/handback"
)

// Inventory lists the files of an unpacked tool, sorted by path.
type Inventory struct {
	Files []InventoryFile `json:"files"`
	// Folder is the folder everything is in, when the top holds one folder and
	// nothing else, not even a link; "" otherwise. It is left out of the digest,
	// which is about the files.
	Folder string `json:"-"`
}

// InventoryFile is one regular file. Path is below the version's files/ folder,
// as a Program's is.
type InventoryFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Exec   bool   `json:"exec,omitempty"`
}

const (
	// maxToolLinkHops is how many links os.Root follows for one path. Linux follows
	// 40, but CuliBox looks at a tool through an os.Root, where a longer chain is an
	// error with no clear reason. So it is refused here, for what it is.
	maxToolLinkHops = 8
	// maxToolNamePart is the longest name of one file that Linux and macOS keep.
	maxToolNamePart = 255
	// importEntryOverhead bounds what one entry adds to a stream besides its content:
	// its header, the records of a long name and a long link, and the padding.
	importEntryOverhead = 8 << 10
	// maxImportTail bounds the zeros after a stream's end. tar fills its last
	// record, which is 10 KiB.
	maxImportTail = 16 << 10
)

// Import reads the tar stream an install container wrote and makes the tree rel
// from it in root, which it returns the inventory of. rel must not exist yet and
// its parent must. The stream is hostile: the archive came from the network and
// the program that unpacked it may have been taken over by it. So an entry is
// placed only when it is a folder, a regular file or a link that stays in the
// tool, under a name no other entry has, and the first one that is not fails the
// whole import, which then removes rel. Nothing is flushed to the disk here:
// Store.Place does that for the whole tree.
//
// A stream says nothing about how its writer ended, so the caller also checks the
// container's exit code before it uses the tree.
func Import(r io.Reader, root *os.Root, rel string, lim Limits) (inv Inventory, err error) {
	if err := root.Mkdir(rel, 0o700); err != nil {
		return Inventory{}, fmt.Errorf("toolstore: make the tool's folder: %w", err)
	}
	defer func() {
		if err != nil {
			inv = Inventory{}
			if rerr := removeTree(root, rel, nil); rerr != nil {
				err = errors.Join(err, fmt.Errorf("toolstore: remove a refused tool: %w", diskCause(rerr)))
			}
		}
	}()
	im := &treeImport{
		root: root, base: path.Join(rel, filesDir), lim: lim,
		top: &importNode{kind: importDir},
	}
	if err := root.Mkdir(im.base, 0o700); err != nil {
		return Inventory{}, fmt.Errorf("toolstore: make the tool's folder: %w", err)
	}
	if err := im.read(r); err != nil {
		return Inventory{}, err
	}
	if err := im.makeLinks(); err != nil {
		return Inventory{}, err
	}
	slices.SortFunc(im.files, func(a, b InventoryFile) int { return cmp.Compare(a.Path, b.Path) })
	inv = Inventory{Files: im.files}
	if len(im.top.kids) == 1 {
		for _, kid := range im.top.kids {
			if kid.kind == importDir {
				inv.Folder = kid.name
			}
		}
	}
	return inv, nil
}

type importKind uint8

const (
	importDir importKind = iota
	importFile
	importLink
)

// importNode is one path of the tree being imported. The tree in memory is what
// names are checked against and links are followed through; nothing is asked of
// the disk, where a file system may fold names or follow a link.
type importNode struct {
	name   string
	kind   importKind
	listed bool // its own entry was read; a folder can be known from a path below it first
	parent *importNode
	kids   map[string]*importNode // by foldToolName

	// A link's text, and what follow found: where it ends and over how many links.
	target string
	end    *importNode
	hops   int
}

type treeImport struct {
	root  *os.Root
	base  string // the tree's files/ folder in root
	lim   Limits
	top   *importNode
	count int   // paths below files/, folders and links too
	total int64 // bytes of regular files
	names int   // bytes of the entries' paths and link targets
	links []importedLink
	files []InventoryFile
}

type importedLink struct {
	path string
	node *importNode
}

func (im *treeImport) read(r io.Reader) error {
	s := &importStream{r: r, left: im.lim.UnpackedBytes + (int64(im.lim.Files)+2)*importEntryOverhead + maxImportTail}
	tr := tar.NewReader(s)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err == nil {
			err = im.entry(hdr, tr)
		}
		if err != nil {
			return im.readError(err)
		}
		s.endEntry()
	}
	if !im.top.listed && len(im.top.kids) == 0 {
		return refuseImport(CodeContainer, "the stream holds no tool")
	}
	return s.checkEnd()
}

// readError makes a refusal of an error that is about the stream's content, and
// keeps the rest, such as a failed write or a pipe that broke.
func (im *treeImport) readError(err error) error {
	var r *Refusal
	switch {
	case errors.As(err, &r):
		return err
	case errors.Is(err, errImportTooLong):
		return &Refusal{Code: CodeTooBigUnpacked, Detail: "the stream is longer than any tool in the limits", Limit: im.lim.UnpackedBytes}
	case errors.Is(err, tar.ErrHeader), errors.Is(err, tar.ErrFieldTooLong), errors.Is(err, io.ErrUnexpectedEOF):
		return refuseImport(CodeContainer, "the stream cannot be read: "+err.Error())
	}
	return fmt.Errorf("toolstore: import a tool: %w", diskCause(err))
}

// diskCause is a file error without its path, which may be an entry's name as the
// archive wrote it.
func diskCause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

func (im *treeImport) entry(hdr *tar.Header, body io.Reader) error {
	kind := importFile
	switch hdr.Typeflag {
	case tar.TypeReg:
	case tar.TypeDir:
		kind = importDir
	case tar.TypeSymlink:
		kind = importLink
	case tar.TypeLink:
		return refuseImport(CodeHardLink, quoteToolName(hdr.Name))
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return refuseImport(CodeDevice, quoteToolName(hdr.Name))
	default:
		// The container's tar writes no other type.
		return refuseImport(CodeContainer, fmt.Sprintf("an entry of type %q: %s", hdr.Typeflag, quoteToolName(hdr.Name)))
	}
	// A sparse file in the newer form has the type of a regular one.
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return refuseImport(CodeContainer, "a sparse file: "+quoteToolName(hdr.Name))
		}
	}

	// archive/tar gives these two as pieces of the whole PAX header, up to 1 MB,
	// and anything kept of them would keep all of it in memory.
	hdr.Name, hdr.Linkname = strings.Clone(hdr.Name), strings.Clone(hdr.Linkname)

	name := hdr.Name
	if kind == importDir {
		name = strings.TrimSuffix(name, "/")
	}
	parts, err := splitToolPath(name)
	if err != nil {
		return err
	}
	if parts[0] != filesDir {
		return refuseImport(CodeBadName, "outside the tool: "+quoteToolName(name))
	}
	parts = parts[1:]
	if len(parts) == 0 {
		if kind != importDir {
			return refuseImport(CodeBadName, "the tool is not a folder")
		}
		return markListed(im.top, name)
	}
	under := strings.Join(parts, "/")
	folders := len(parts) - 1
	if kind == importDir {
		folders++
	}
	if len(under) > im.lim.PathBytes || folders > im.lim.Depth {
		return refuseImport(CodeBadName, "too long or too deep: "+quoteToolName(under))
	}
	// Names are kept in memory, so their sum has a bound too. The code is that of too
	// many files, and its number is how many of them fitted.
	im.names += len(under)
	if kind == importLink {
		im.names += len(hdr.Linkname)
	}
	if im.names > im.lim.NameBytes {
		return &Refusal{Code: CodeTooManyFiles, Detail: "the file names are too long together", Limit: int64(im.count)}
	}

	at, atPath := im.top, im.base
	for _, part := range parts[:len(parts)-1] {
		if at, err = im.folder(at, atPath, part); err != nil {
			return err
		}
		atPath += "/" + part
	}
	last := parts[len(parts)-1]
	if kind == importDir {
		dir, err := im.folder(at, atPath, last)
		if err != nil {
			return err
		}
		return markListed(dir, under)
	}
	if kid, err := at.kid(last); err != nil {
		return err
	} else if kid != nil {
		return refuseImport(CodeBadName, "twice: "+quoteToolName(under))
	}
	node, err := im.add(at, last, kind)
	if err != nil {
		return err
	}
	if kind == importFile {
		return im.file(hdr, body, under)
	}
	if !plainToolText(hdr.Linkname) || len(hdr.Linkname) > im.lim.PathBytes {
		return refuseImport(CodeBadName, "the target of the link "+quoteToolName(under))
	}
	if hdr.Linkname == "" || handback.OutsideRoot(under, hdr.Linkname) {
		return refuseImport(CodeLinkOut, quoteToolName(under)+" -> "+quoteToolName(hdr.Linkname))
	}
	node.target = hdr.Linkname
	im.links = append(im.links, importedLink{path: under, node: node})
	return nil
}

// markListed marks a folder's own entry as read. A second one is a duplicate.
func markListed(dir *importNode, name string) error {
	if dir.listed {
		return refuseImport(CodeBadName, "twice: "+quoteToolName(name))
	}
	dir.listed = true
	return nil
}

// folder is the folder name in parent, made when it is new. A link is no folder,
// so nothing is ever placed through one.
func (im *treeImport) folder(parent *importNode, parentPath, name string) (*importNode, error) {
	kid, err := parent.kid(name)
	if err != nil {
		return nil, err
	}
	if kid != nil {
		if kid.kind != importDir {
			return nil, refuseImport(CodeBadName, "not a folder: "+quoteToolName(name))
		}
		return kid, nil
	}
	if kid, err = im.add(parent, name, importDir); err != nil {
		return nil, err
	}
	return kid, im.root.Mkdir(parentPath+"/"+name, 0o700)
}

// kid is parent's entry of that name, or nil. A name that differs from it only in
// capital letters is refused on every system: on a Mac the two are one file.
func (n *importNode) kid(name string) (*importNode, error) {
	kid := n.kids[foldToolName(name)]
	if kid != nil && kid.name != name {
		return nil, refuseImport(CodeCaseClash, quoteToolName(kid.name)+" and "+quoteToolName(name))
	}
	return kid, nil
}

func (im *treeImport) add(parent *importNode, name string, kind importKind) (*importNode, error) {
	if im.count >= im.lim.Files {
		return nil, &Refusal{Code: CodeTooManyFiles, Limit: int64(im.lim.Files)}
	}
	im.count++
	kid := &importNode{name: name, kind: kind, parent: parent}
	if parent.kids == nil {
		parent.kids = map[string]*importNode{}
	}
	parent.kids[foldToolName(name)] = kid
	return kid, nil
}

// file writes one regular file. Of the entry's mode only "can be run" is kept.
func (im *treeImport) file(hdr *tar.Header, body io.Reader, under string) error {
	if hdr.Size > im.lim.UnpackedBytes-im.total {
		return &Refusal{Code: CodeTooBigUnpacked, Limit: im.lim.UnpackedBytes}
	}
	im.total += hdr.Size
	f, err := im.root.OpenFile(im.base+"/"+under, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), body)
	exec, mode := hdr.Mode&0o111 != 0, os.FileMode(0o400)
	if exec {
		mode = 0o500
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	im.files = append(im.files, InventoryFile{Path: under, Size: hdr.Size, SHA256: hex.EncodeToString(sum.Sum(nil)), Exec: exec})
	return nil
}

// makeLinks follows every link through the finished tree and then makes them. It
// comes last so that no link is on the disk while files are written.
func (im *treeImport) makeLinks() error {
	for _, l := range im.links {
		if err := im.follow(l.node, 1); err != nil {
			return err
		}
	}
	for _, l := range im.links {
		if err := im.root.Symlink(l.node.target, im.base+"/"+l.path); err != nil {
			return fmt.Errorf("toolstore: import a tool: %w", diskCause(err))
		}
	}
	return nil
}

// follow finds where a link ends, as a system would: step by step, with ".."
// taken from the folder a step really reached. It must end at a file or folder of
// the tool. Each link is followed once, so links that name one another many times
// cost no more than their text. depth is how many links led here;
// it also ends a circle.
func (im *treeImport) follow(link *importNode, depth int) error {
	if link.end != nil {
		return nil
	}
	if depth > maxToolLinkHops {
		return refuseImport(CodeLinkOut, "a link that leads round or too far: "+quoteToolName(link.name))
	}
	at, hops := link.parent, 1
	for _, step := range strings.Split(link.target, "/") {
		if at.kind != importDir {
			return refuseImport(CodeLinkOut, "a link through a file: "+quoteToolName(link.name))
		}
		switch step {
		case "", ".":
			continue
		case "..":
			if at.parent == nil {
				return refuseImport(CodeLinkOut, "a link that leaves the tool: "+quoteToolName(link.name))
			}
			at = at.parent
			continue
		}
		kid := at.kids[foldToolName(step)]
		if kid == nil || kid.name != step {
			return refuseImport(CodeLinkOut, "a link to nothing: "+quoteToolName(link.name))
		}
		if kid.kind == importLink {
			if err := im.follow(kid, depth+1); err != nil {
				return err
			}
			hops += kid.hops
			kid = kid.end
		}
		at = kid
	}
	if hops > maxToolLinkHops {
		return refuseImport(CodeLinkOut, "a link that leads too far: "+quoteToolName(link.name))
	}
	link.end, link.hops = at, hops
	return nil
}

// importStream is the container's output as the tar reader sees it. It ends a stream
// that is longer than any tool in the limits, which archive/tar would read on and
// on (a run of long-name records is one call), and knows what came after the last
// entry.
type importStream struct {
	r    io.Reader
	left int64
	n    int64 // bytes read
	end  int64 // where the last entry ends, its padding included
	data bool  // a byte behind end is not zero
}

var errImportTooLong = errors.New("the stream is too long")

func (s *importStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.left <= 0 {
		return 0, errImportTooLong
	}
	n, err := s.r.Read(p[:min(int64(len(p)), s.left)])
	s.left -= int64(n)
	if !s.data {
		behind := p[min(max(s.end-s.n, 0), int64(n)):n]
		s.data = slices.ContainsFunc(behind, func(b byte) bool { return b != 0 })
	}
	s.n += int64(n)
	return n, err
}

// endEntry marks the end of an entry whose content was read. archive/tar reads no
// byte ahead, so only the padding to the next block of 512 is still to come.
func (s *importStream) endEntry() {
	s.end, s.data = (s.n+511)&^511, false
}

// checkEnd is for a stream archive/tar has read to its end. It takes one that just
// stops behind an entry for a whole one, and does not look behind the end mark; tar
// writes two empty blocks and then only zeros. They are counted from the last
// entry's end, because a file's content can end in zeros too. Reading to the end
// also lets the container finish its last write.
func (s *importStream) checkEnd() error {
	if s.n-s.end != 1024 {
		return refuseImport(CodeContainer, "the stream ends early")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(s, maxImportTail+1))
	if err != nil {
		return fmt.Errorf("toolstore: import a tool: %w", diskCause(err))
	}
	if n > maxImportTail || s.data {
		return refuseImport(CodeContainer, "the stream does not end as a tar does")
	}
	return nil
}

// WrapperCode names a fixed wrapper template of this package, for a shipped tool
// whose programs need settings of CuliBox to run.
type WrapperCode string

const (
	// WrapperNone is a tool whose programs run as they are.
	WrapperNone WrapperCode = ""
	// WrapperGcloud is gcloud on the image's Python.
	WrapperGcloud WrapperCode = "gcloud"
)

// gcloudWrapper is what every program of gcloud is started through:
//
//   - CLOUDSDK_PYTHON: gcloud ships without the Python it bundles, and looks for
//     that one unless told;
//   - CLOUDSDK_CONFIG: its settings folder, in the box home;
//   - the two CLOUDSDK_ switches: the store is read-only and the pin is exact,
//     so it neither looks for updates nor reports usage;
//   - PYTHONPYCACHEPREFIX: Python cannot keep what it compiles beside the
//     read-only files. The full source path goes below the prefix, so two
//     versions never share a file.
const gcloudWrapper = `#!/bin/sh
export CLOUDSDK_PYTHON=/usr/bin/python3
export CLOUDSDK_CONFIG="${CLOUDSDK_CONFIG:-$HOME/.config/gcloud}"
export CLOUDSDK_CORE_DISABLE_USAGE_REPORTING=true
export CLOUDSDK_COMPONENT_MANAGER_DISABLE_UPDATE_CHECK=true
export PYTHONPYCACHEPREFIX="$HOME/.cache/culibox-tools/pycache"
`

// wrappers is the script of each wrapper's code. Which tool has which is on its
// pin (library.ToolSpec.Env).
var wrappers = map[WrapperCode]string{WrapperGcloud: gcloudWrapper}

// validWrapper reports whether w names a wrapper this package has, or none.
func validWrapper(w WrapperCode) bool { return w == WrapperNone || wrappers[w] != "" }

// MakeBin makes the bin/ folder of the imported tree rel: one entry per named
// program, and nothing for the other programs the tool holds. A program is a file
// that can be run, or a link that ends at one, both inside files/. Its entry is a
// link to it, or with a wrapper a script that starts it where a box sees it,
// below entry and vid. A tool without a wrapper needs neither.
func MakeBin(root *os.Root, rel, entry, vid string, programs []Program, wrapper WrapperCode) error {
	if !validWrapper(wrapper) {
		return fmt.Errorf("toolstore: no wrapper %q", wrapper)
	}
	if wrapper != WrapperNone && (!ValidName(entry) || !ValidVid(vid)) {
		return fmt.Errorf("toolstore: the wrapper %q needs an entry and a version, not %q and %q", wrapper, entry, vid)
	}
	if len(programs) == 0 {
		return refuseImport(CodeNoProgram, "no program is named")
	}
	files, err := root.OpenRoot(path.Join(rel, filesDir))
	if err != nil {
		return fmt.Errorf("toolstore: open the tool's files: %w", err)
	}
	defer files.Close()
	names := map[string]string{}
	for _, p := range programs {
		if !ValidProgramName(p.Name) {
			return refuseImport(CodeBadName, "the program name "+quoteToolName(p.Name))
		}
		if _, err := splitToolPath(p.Path); err != nil {
			return err
		}
		if other, ok := names[foldToolName(p.Name)]; ok {
			if other == p.Name {
				return refuseImport(CodeBadName, "two programs named "+quoteToolName(p.Name))
			}
			return refuseImport(CodeCaseClash, "the programs "+quoteToolName(other)+" and "+quoteToolName(p.Name))
		}
		names[foldToolName(p.Name)] = p.Name
		// files is a root of its own, so a link that leaves files/ is an error here.
		fi, err := files.Stat(p.Path)
		if err != nil {
			return refuseImport(CodeNoProgram, quoteToolName(p.Path)+": "+diskCause(err).Error())
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			return refuseImport(CodeNoProgram, quoteToolName(p.Path)+" is not a file that can be run")
		}
	}

	bin := path.Join(rel, binDir)
	if err := root.Mkdir(bin, 0o700); err != nil {
		return fmt.Errorf("toolstore: make the bin folder: %w", err)
	}
	for _, p := range programs {
		if wrapper == WrapperNone {
			err = root.Symlink("../"+filesDir+"/"+p.Path, bin+"/"+p.Name)
		} else {
			// Only the template and checked names go into the script, never
			// anything a download holds.
			at := path.Join(bundle.BoxToolsDir, entry, vid, filesDir, p.Path)
			err = writeScript(root, bin+"/"+p.Name, wrappers[wrapper]+"exec "+shellQuote(at)+` "$@"`+"\n")
		}
		if err != nil {
			return fmt.Errorf("toolstore: add a program: %w", diskCause(err))
		}
	}
	return nil
}

// writeScript makes a script that can be run, with the mode the store keeps.
func writeScript(root *os.Root, name, text string) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Chmod(0o500), f.Close())
}

// shellQuote is s as one word of a shell script, with nothing in it expanded.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// splitToolPath takes a relative path apart. It refuses every spelling with a
// second meaning: absolute, "." and ".." and empty parts, and text plainToolText
// refuses.
func splitToolPath(p string) ([]string, error) {
	if !plainToolText(p) {
		return nil, refuseImport(CodeBadName, quoteToolName(p))
	}
	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > maxToolNamePart {
			return nil, refuseImport(CodeBadName, quoteToolName(p))
		}
	}
	return parts, nil
}

// plainToolText reports whether s is UTF-8 without a backslash, a control character
// (NUL and newline are two), or a character no one sees that changes how the rest
// reads: a format character, such as a turn of the writing direction, or a line or
// paragraph separator.
func plainToolText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r == '\\' || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	})
}

// foldToolName is one spelling for all names that differ only in case. Some letters
// have more than two forms, so it takes the smallest of a letter's circle.
func foldToolName(s string) string {
	return strings.Map(func(r rune) rune {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			low = min(low, f)
		}
		return low
	}, s)
}

// quoteToolName is a name out of an archive for the log: one line, and not too long.
func quoteToolName(s string) string {
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return fmt.Sprintf("%q", s)
}

func refuseImport(code, detail string) *Refusal { return &Refusal{Code: code, Detail: detail} }
