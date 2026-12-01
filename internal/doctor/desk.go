package doctor

import (
	"github.com/culiops/culibox/internal/desk"
)

// deskRunning is the running build as desk.GuidesVersion labels the guides it
// writes: the version, else "dev (<commit>)".
func deskRunning(version, commit string) string {
	switch {
	case version != "":
		return version
	case commit != "":
		return "dev (" + commit + ")"
	}
	return "dev"
}

// checkDesk is the `desk` row: where Desk is, whether it is CuliBox's, and
// which build wrote its guides. It is always Info (Desk is optional) and only
// reads: desk.New reads nothing, State and GuidesVersion open through handles
// and never write, so doctor never creates or repairs Desk. Protected folders
// are not passed: that list needs the box VM's paths, and the row only names
// what is at the recorded or default path. running is deskRunning's label.
func checkDesk(home, dataDir string, defaultInstance bool, running string) Result {
	const check = "desk"
	d := desk.New(desk.Options{Home: home, DataDir: dataDir, DefaultInstance: defaultInstance})
	st := d.State()
	switch st.Kind {
	case desk.Absent:
		return Result{Info, check, "not created yet: " + st.Path}
	case desk.Ours:
		detail := st.Path + " (CuliBox's), "
		v, ok := desk.GuidesVersion(st.Path)
		switch {
		case !ok:
			detail += "no guides yet"
		case v == running:
			detail += "guides " + v
		default:
			detail += "guides older: " + v + " (this build is " + running + "; they refresh the next time a session starts in Desk)"
		}
		return Result{Info, check, detail}
	case desk.Foreign:
		return Result{Info, check, "not CuliBox's: " + st.Reason}
	}
	return Result{Info, check, "needs attention: " + st.Reason}
}
