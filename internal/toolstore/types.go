// Package toolstore is the host-side store of programs that are not in the box
// image. The host installs a tool into <data>/tools, a box reads the version its
// project uses, and no box can write it.
package toolstore

import (
	"regexp"
	"time"
)

// Arch is the processor a tool is built for: the box image's, which on a Mac is
// the box VM's.
type Arch string

const (
	ArchAMD64 Arch = "amd64"
	ArchARM64 Arch = "arm64"
)

// ValidArch reports whether a is a processor the store keeps tools for.
func ValidArch(a Arch) bool { return a == ArchAMD64 || a == ArchARM64 }

const (
	// VidPattern is the rule for a version id, one folder of the store. It
	// holds no "/" and no ":", so it cannot leave its folder or split the
	// box's tool path.
	VidPattern = `^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$`
	// NamePattern is the Library's rule for an entry name. The store holds its
	// own copy because it does not import the Library; a test there pins the
	// two equal.
	NamePattern = `^[a-z0-9][a-z0-9_-]{0,62}$`
	// ProgramNamePattern is the rule for the name a program is run by: one file
	// name in the version's bin/ folder. The Library pins its copy equal.
	ProgramNamePattern = `^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`
)

var (
	vidRE  = regexp.MustCompile(VidPattern)
	nameRE = regexp.MustCompile(NamePattern)
	progRE = regexp.MustCompile(ProgramNamePattern)
)

// ValidVid reports whether v is an acceptable version id.
func ValidVid(v string) bool { return vidRE.MatchString(v) }

// ValidName reports whether s is an acceptable entry name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidProgramName reports whether s is an acceptable program name.
func ValidProgramName(s string) bool { return progRE.MatchString(s) }

// Program is one command a tool adds: the name it is run by, and where its file
// is inside the version's files/ folder.
type Program struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// maxToolNameBytes bounds the paths and link targets of one tool together. The
// import keeps each of them in memory, and the other limits allow 200 MB of them.
// A real tool is far inside: those of gcloud 595.0.0 are about 2 MB together.
const maxToolNameBytes = 32 << 20

// Limits bound the store and one install.
type Limits struct {
	DownloadBytes int64 // one download
	UnpackedBytes int64 // one tool unpacked
	Files         int   // files of one tool
	PathBytes     int   // one path inside a tool
	Depth         int   // folders of one path inside a tool
	NameBytes     int   // all paths and link targets of one tool together
	StoreBytes    int64 // the whole store, every processor
	FreeBytes     int64 // free disk that must remain after an install

	JobTime  time.Duration // one install, start to end
	Waiting  int           // jobs waiting behind the running one
	CheckTTL time.Duration // a staged check that is not added is then removed
	LogBytes int64         // log kept per version, its head and tail
	LogTail  int           // log lines a row shows

	// The install container. Memory is also its swap limit.
	Memory    string
	PidsLimit int
	TmpSize   string
}

// DefaultLimits are the limits CuliBox runs with. They are technical choices,
// not measured, in the style of the Library's.
func DefaultLimits() Limits {
	return Limits{
		DownloadBytes: 1 << 30, UnpackedBytes: 2 << 30, Files: 200000, PathBytes: 1024, Depth: 48, NameBytes: maxToolNameBytes,
		StoreBytes: 20 << 30, FreeBytes: 2 << 30,
		JobTime: 20 * time.Minute, Waiting: 8, CheckTTL: 15 * time.Minute, LogBytes: 256 << 10, LogTail: 40,
		Memory: "2g", PidsLimit: 256, TmpSize: "256m",
	}
}

// The reasons an install is refused. A code is kept in state.json and the words
// a person reads are made from it elsewhere, so a value never changes.
const (
	CodeDownload       = "download"
	CodeTooLarge       = "too_large"
	CodeRedirect       = "redirect"
	CodeChecksum       = "checksum"
	CodeAddress        = "address"
	CodeLinkOut        = "link_out"
	CodeHardLink       = "hard_link"
	CodeDevice         = "device"
	CodeCaseClash      = "case_clash"
	CodeTooManyFiles   = "too_many_files"
	CodeTooBigUnpacked = "too_big_unpacked"
	CodeBadName        = "bad_name"
	CodeNoProgram      = "no_program"
	CodeOtherArch      = "other_arch"
	CodeOtherSystem    = "other_system"
	CodeDisk           = "disk"
	CodeStoreFull      = "store_full"
	CodeTimeout        = "timeout"
	CodeCancelled      = "cancelled"
	CodeContainer      = "container"
	CodeBoxUnavailable = "box_unavailable" // docker or the box image cannot be used; Refusal.Text says why
)

// Refusal is an install step that said no.
type Refusal struct {
	Code   string // one of the Code constants
	Detail string // for the log, never shown as the reason
	Text   string // of CodeBoxUnavailable alone: the reason and the next step, for people
	Limit  int64  // the limit that was passed, for the codes that have one
}

func (r *Refusal) Error() string {
	if r.Detail == "" {
		return "toolstore: " + r.Code
	}
	return "toolstore: " + r.Code + ": " + r.Detail
}
