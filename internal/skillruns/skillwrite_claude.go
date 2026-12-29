package skillruns

import "path/filepath"

// claudeWritePlaces are where a SKILL.md that can be written may be: the folder
// of the skill name in the project's skills folder, in the person's and in each
// account's. The skills folder and the one it is in (.claude, or an account's
// claude) must be real folders, as the skill's own.
func (r *reading) claudeWritePlaces(p Project, name string) []skillPlace {
	place := func(whose, skills string) skillPlace {
		own := filepath.Dir(skills)
		return skillPlace{whose: whose, base: filepath.Dir(own), parts: []string{filepath.Base(own), filepath.Base(skills), name}}
	}
	var out []skillPlace
	if filepath.IsAbs(p.Folder) {
		out = append(out, place(WhoseProject, filepath.Join(p.Folder, ".claude", "skills")))
	}
	for i, skills := range r.claudePersonSkills(r.c.Home, r.c.DataDir) {
		at := place(WhosePerson, skills)
		at.account = i > 0 // the home's comes first
		out = append(out, at)
	}
	return out
}
