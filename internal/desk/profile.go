package desk

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/culiops/culibox/internal/config"
)

// BaseProfileName is the Desk profile's name when nothing else has it.
const BaseProfileName = "desk"

// AssignName is the built-in Desk profile's name. A recorded name (desk.json's
// profile_name) is kept as it is; the first time, the first of desk,
// desk-culibox, desk-culibox-2, ... that is not in taken. taken holds the names
// of every other profile, so at that first choice the user's own profile is not
// shadowed. A recorded name is not checked again: if a config agent later gets
// that name, the Desk profile wins (the boot code warns, see deskSeed).
func AssignName(taken []string, recorded string) string {
	if recorded != "" {
		return recorded
	}
	if !slices.Contains(taken, BaseProfileName) {
		return BaseProfileName
	}
	if n := BaseProfileName + "-culibox"; !slices.Contains(taken, n) {
		return n
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-culibox-%d", BaseProfileName, i); !slices.Contains(taken, n) {
			return n
		}
	}
}

// Profile is the built-in Desk profile: the agent bin of the configured Claude
// entry, boxed by default, working in the Desk folder, with no binding of any
// kind, no context paths and the default egress and options. It is not
// box-only: work on this machine (its disks, its tools) needs the host, and that
// risk lands on the user, so New session offers Host and the profile's tier can
// be changed, as for any profile. Box stays the default (the safest setting).
func Profile(name, bin, path string) config.AgentConfig {
	return config.AgentConfig{
		Name:       name,
		Bin:        bin,
		Runtime:    config.RuntimeBox,
		DefaultCwd: path,
	}
}

// LockedFields are the profile fields (by their json names) the user cannot
// change on the Desk profile: its folder and every credential (bindings,
// tokens and secrets). Its tier (runtime, box_only) is the user's.
func LockedFields() []string {
	return []string{"default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"}
}

// Lock returns p with the locked fields forced to the Desk profile's values
// for the folder at path. Every other field, the tier included, is p's own.
func Lock(p config.AgentConfig, path string) config.AgentConfig {
	p.DefaultCwd = path
	p.CloneOf = ""
	p.AWS = nil
	p.AWSConnections = nil
	p.GitHub = nil
	p.Tokens = nil
	p.Secrets = nil
	return p
}

// LockedDiffers reports whether a and b differ in a locked field. Only those
// fields are compared, and an empty list is the same as none.
func LockedDiffers(a, b config.AgentConfig) bool {
	if a.DefaultCwd != b.DefaultCwd || a.CloneOf != b.CloneOf {
		return true
	}
	if !reflect.DeepEqual(a.AWS, b.AWS) || !reflect.DeepEqual(a.GitHub, b.GitHub) {
		return true
	}
	return !slices.Equal(a.AWSConnections, b.AWSConnections) || !slices.Equal(a.Tokens, b.Tokens) ||
		!slices.Equal(a.Secrets, b.Secrets)
}

// ErrGuidesWorkspace: a spawn's workspace is Desk's guides folder or inside it.
// CuliBox replaces that folder on every guides sync, so no session may work there.
var ErrGuidesWorkspace = errors.New("the workspace is inside Desk's guides folder")

// GuidesWorkspaceError is the refusal of a spawn whose workspace path is in
// Desk's guides folder; it is ErrGuidesWorkspace and its text is a full sentence
// for the user.
func GuidesWorkspaceError(path string) error {
	return &deskError{kind: ErrGuidesWorkspace,
		msg: path + " is inside Desk's guides folder, which CuliBox replaces; choose another folder."}
}

// ErrGitInDesk: a spawn in Desk's folder while it holds a repository CuliBox
// never makes: a .git, or the files of a git directory (a HEAD with objects, refs
// or commondir, a bare layout; Prepared.Git).
var ErrGitInDesk = errors.New("Desk's folder holds a git repository that CuliBox did not make")

// GitInDeskError is the refusal of a spawn in Desk's folder (or a Host one in a
// folder inside it) while the folder at path holds a repository; it is
// ErrGitInDesk and its text is a full sentence for the user. entry is what was
// found, as GitEntry says: ".git", or "HEAD" for the files of a git directory.
func GitInDeskError(path, entry string) error {
	if entry == "HEAD" {
		return &deskError{kind: ErrGitInDesk,
			msg: path + " holds the files of a git repository (HEAD with objects, refs or commondir) that CuliBox did not make. A boxed session can write them, and git on this machine would run what their config says, so CuliBox starts no session in Desk while they are there. Look at them and remove them yourself, then start again."}
	}
	return &deskError{kind: ErrGitInDesk,
		msg: path + " holds a .git that CuliBox did not make. A boxed session can write one, and git on this machine would run what its config says, so CuliBox starts no session in Desk while it is there. Look at it and remove it yourself, then start again."}
}

// GitUnresolvedError: a Host start in a folder of Desk that exists but cannot be
// resolved (a real path too long, a link loop), so the folders git would walk
// cannot be checked (#404). cause is the reason only, never the resolved path.
func GitUnresolvedError(path string, cause error) error {
	return &deskError{kind: ErrGitInDesk,
		msg: "CuliBox cannot resolve " + path + " (" + cause.Error() + "), so it cannot tell which .git git would use there. Start the session in another folder."}
}

// GitOutsideDeskError: a Host start in a folder of Desk that leads to a folder
// outside it. Git there walks folders a box may have chosen (its own home, say),
// which CuliBox does not check (#404).
func GitOutsideDeskError(path string) error {
	return &deskError{kind: ErrGitInDesk,
		msg: path + " leads to a folder outside Desk, where a boxed session may have left a .git that git on this machine would follow, so CuliBox does not start a host session through it. Start the session in a folder of Desk that is not reached through a link."}
}

// GitCeilingPathError: a Host start in Desk's folder or inside it where the
// parent of Desk's resolved path holds a ':'. Git splits GIT_CEILING_DIRECTORIES
// on ':' with no escape, so the ceiling that keeps git from walking above Desk
// cannot name that parent, and CuliBox refuses instead of starting without it. It
// is ErrGitInDesk. Desk's folder cannot be moved from the page once it is made
// (CuliBox keeps one Desk), so the second step is the one in the Desk docs: move
// the folder away and make Desk again at a path without a ':'.
func GitCeilingPathError(parent string) error {
	return &deskError{kind: ErrGitInDesk,
		msg: "Desk is in " + parent + ", whose path holds a ':', which git cannot take as the folder to stop at, so CuliBox does not start a host session in Desk: git there could walk above Desk to a repository a box left. Start the session in a box, or move Desk's folder away and make Desk again in a folder whose path has no ':'."}
}

// ErrDeskBusy: a spawn that would put a boxed and a Host session where the box
// can write what git run by the Host session reads (#404): Desk's folder, a folder
// inside it, or a folder that holds it. The box can leave a .git there that git
// on this machine would follow.
var ErrDeskBusy = errors.New("a boxed and a Host session cannot use the same Desk folder at the same time")

// DeskBusyError is the refusal of a spawn while sessions of the other tier use
// the folder; it is ErrDeskBusy and its text is a full sentence for the user,
// ending in the one step that clears it. hostSpawn: the refused spawn is the Host
// one (the live ones are boxed). who lists the live sessions, already quoted (at
// most three, then "and N more"); many says there is more than one. "" means
// only a spawn in flight conflicts: waiting does not clear that, because the
// session that started would refuse this one in turn, so the step is to stop it
// once it has started.
func DeskBusyError(hostSpawn bool, who string, many bool) error {
	if who == "" {
		return &deskError{kind: ErrDeskBusy,
			msg: "Another session is starting in this folder or one that overlaps it right now, and CuliBox does not run a boxed and a Host session on such folders at the same time. Once it has started, stop it, then start this session again."}
	}
	subject, verb, they := "The session "+who, "runs", "it"
	if many {
		subject, verb, they = "The sessions "+who, "run", "they"
	}
	if hostSpawn {
		return &deskError{kind: ErrDeskBusy,
			msg: subject + " " + verb + " boxed with write access to this folder or to a link in its path, and a box can leave a .git there, or point that link at one, that git on this machine would follow, so CuliBox does not start a host session here while " + they + " " + verb + ". Stop " + stopObj(many) + " first."}
	}
	return &deskError{kind: ErrDeskBusy,
		msg: subject + " " + verb + " on the host in this folder, inside it, or through a link in it, and a box that can write this folder could leave a .git there, or point that link at one, that the host session would follow, so CuliBox does not start one while " + they + " " + verb + ". Stop " + stopObj(many) + " first."}
}

func stopObj(many bool) string {
	if many {
		return "them"
	}
	return "it"
}

// The refusals of a Host spawn in Desk, or in a folder inside it, because
// of a box that can write the folder (#404). Each is ErrDeskBusy and a full
// sentence ending in the one step that clears it; none shows docker's own text, a
// box name, an instance or a path. A box can leave a .git that git on this
// machine would follow, so a Host session waits until the box is gone.

// BoxOverDeskError: an idle box over the folder (no session uses it) could not be
// stopped yet.
func BoxOverDeskError() error {
	return &deskError{kind: ErrDeskBusy,
		msg: "A box over this folder or over a link in its path is still stopping and CuliBox could not remove it yet, so it does not start a host session here. Try again in a moment."}
}

// BoxRunningOverDeskError: a box over the folder that CuliBox may not stop is
// running (a live session uses it, or it is another instance's).
func BoxRunningOverDeskError() error {
	return &deskError{kind: ErrDeskBusy,
		msg: "A box over this folder or over a link in its path is still running, so CuliBox does not start a host session here. Stop the sessions that use it first."}
}

// BoxNotOursOverDeskError: a box over the folder that CuliBox may not stop and
// that no session of this CuliBox uses (another instance's, an older CuliBox's, a
// container whose labels cannot be read). The step is to stop or remove that box.
func BoxNotOursOverDeskError() error {
	return &deskError{kind: ErrDeskBusy,
		msg: "A box that may use this folder or a link in its path is running and no session of this CuliBox uses it, so CuliBox does not start a host session here. Stop or remove that box (the CuliBox log says which), then start again."}
}

// BoxCheckFailedError: the check for a box over the folder did not finish (Docker
// did not answer, or the listing failed otherwise).
func BoxCheckFailedError() error {
	return &deskError{kind: ErrDeskBusy,
		msg: "CuliBox could not check whether a box over this folder is still running (Docker did not answer). Try again."}
}

// ProfileName is the name of the Desk profile, as set by SetProfileName ("" =
// not set, as in a Desk that has no profile because Claude is not configured).
func (d *Desk) ProfileName() string {
	d.nmu.Lock()
	defer d.nmu.Unlock()
	return d.profileName
}

// SetProfileName keeps the Desk profile's name in memory. It writes nothing:
// boot never writes desk.json. Create and Repair copy the name into it, and
// RecordProfileName writes it on its own.
func (d *Desk) SetProfileName(name string) {
	d.nmu.Lock()
	d.profileName = name
	d.nmu.Unlock()
}

// RecordProfileName writes the profile's name into desk.json, keeping its other
// fields and making the file when it is absent. It is for an explicit user
// action (the first save of the Desk profile's override), never for boot. With
// no name set, or when desk.json already holds it, it writes nothing. A file it
// cannot read is an error and is left as it is.
func (d *Desk) RecordProfileName() error {
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	name := d.ProfileName()
	if name == "" {
		return nil
	}
	f, _, err := Load(d.opts.DataDir)
	if err != nil {
		return err
	}
	if f.ProfileName == name {
		return nil
	}
	f.ProfileName = name
	return Save(d.opts.DataDir, f)
}

// NeedsClaudeReason is why Desk has no profile (and so no button) when no
// `claude` agent is configured. /api/desk carries it with an empty profile.
const NeedsClaudeReason = "Desk needs Claude Code configured (culibox init)."

// OneClick is desk.json's one_click_profile: the profile the Desk button starts.
// "" is Desk's own profile (also when desk.json is absent or unreadable).
func (d *Desk) OneClick() string {
	f, _, err := Load(d.opts.DataDir)
	if err != nil {
		return ""
	}
	return f.OneClickProfile
}

// SetOneClick writes the one-click profile into desk.json, keeping its other
// fields and making the file when it is absent (before the folder exists too:
// a setting made by an explicit user action). It also records the Desk
// profile's name, like every explicit write of the file. The caller checks that
// the profile exists. A file it cannot read is an error and is left as it is.
// Like RecordProfileName it takes the desk lock, so never call it while holding
// ProfileManager's mutex.
func (d *Desk) SetOneClick(profile string) error {
	unlock, err := d.lock()
	if err != nil {
		return err
	}
	defer unlock()
	f, _, err := Load(d.opts.DataDir)
	if err != nil {
		return err
	}
	f.OneClickProfile = profile
	if name := d.ProfileName(); name != "" {
		f.ProfileName = name
	}
	return Save(d.opts.DataDir, f)
}

// GuidesVersion is the build that wrote the guides in Desk's folder (see the
// package function), "" when there are none.
func (d *Desk) GuidesVersion() string {
	v, _ := GuidesVersion(d.Path())
	return v
}
