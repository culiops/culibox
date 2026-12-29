package skillruns

import (
	"path/filepath"
	"slices"
)

// claudeWritePlaces are where a SKILL.md that can be written may be: the folder
// of the skill name in the project's skills folder, in the person's and in each
// account's. The skills folder and the one it is in (.claude, or an account's
// claude) must be real folders, as the skill's own.
func (r *reading) claudeWritePlaces(p Project, name string) []skillPlace {
	folders := r.claudePersonSkills(r.c.Home, r.c.DataDir)
	if filepath.IsAbs(p.Folder) {
		folders = slices.Insert(folders, 0, filepath.Join(p.Folder, ".claude", "skills"))
	}
	out := make([]skillPlace, 0, len(folders))
	for _, skills := range folders {
		own := filepath.Dir(skills)
		out = append(out, skillPlace{filepath.Dir(own), []string{filepath.Base(own), filepath.Base(skills), name}})
	}
	return out
}
