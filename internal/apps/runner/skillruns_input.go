package runner

// The records of past skill runs as a step input: in/_skill_runs/ of the one
// step whose source has skill_runs. It holds what a person said, so it is made
// when that step starts, lives in the step's folder alone (never under runs/),
// and nothing of it is logged.
//
// index.json is skillruns.Input without the bodies of the loaded texts, the
// skills and the rules files, plus the picked names. The bodies are beside it:
//
//	texts/<sha>.md   for each sha in "texts": a text a run loaded that is
//	                 today's SKILL.md. A run whose "text_sha" is not in "texts"
//	                 loaded a text that is not known to be today's, and only its
//	                 sha is here ("" when it was not read)
//	skills/<n>.md    today's SKILL.md of the skill with that "n", when its
//	                 "sha" is not ""
//	rules/<n>.md     the rules file with that "n"
//
// Every list is there, empty ones too. An example, broken into lines:
//
//	{"version": 1,
//	 "picked": ["release-notes", "gone-skill"],
//	 "runs": [{"skill": "release-notes", "agent": "some-agent", "session": "s1", "id": "r1",
//	   "text_sha": "<sha>", "tier": "host", "start": "2026-12-16T10:00:00Z",
//	   "end": "2026-12-16T10:01:00Z", "ended": "session_end",
//	   "messages": [{"at": "2026-12-16T10:00:00Z", "how": "typed", "before": "Done?", "text": "no, shorter"}],
//	   "interrupts": 0, "refused": 0, "left_out": 0, "unread": 0}],
//	 "texts": ["<sha>"],
//	 "notes": [{"name": "n.md", "session": "s1", "text": "keep it short", "tier": "box"}],
//	 "skills": [{"n": 1, "name": "release-notes", "sha": "<sha>", "file_sha": "<sha>", "whose": "project"},
//	            {"n": 2, "name": "gone-skill", "sha": "", "file_sha": "", "whose": "missing"}],
//	 "rules": [{"n": 1, "name": "AGENTS.md"}],
//	 "not_read": ["1 conversation file could not be read"],
//	 "late": {"host": 140}}
//
// "tier" is host or box; "how" is typed, queued, accepted, picked or unknown;
// "ended" is next_skill, clear, messages or session_end; "whose" is project,
// person, linked, library, plugin or missing. A skill's "sha" is of the text a
// run loads (its body); "file_sha" is skillruns.Skill.FileSHA, of the whole
// file's bytes, by which CuliBox finds that file again. An entry of "skills"
// and of "rules" has "box_may_write": true when a box can write the file it is
// of, has written there, or could have chosen it by a link on the way to it
// (skillruns.Skill.BoxMayWrite); it is left out otherwise. Such a text may be a
// box agent's words. Where a skill is on the Host (skillruns.Skill.Place) is
// not handed over: an app gets no path of the Host. "late" names each tier whose
// records were not all read because the time for reading ran out, with how many of
// its conversation files were left (skillruns.Input.Late).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/skillruns"
)

const (
	skillRunsIndexFile = "index.json"
	// maxSkillRunsBytes is the most the files of in/_skill_runs/ hold together.
	maxSkillRunsBytes = 64 << 20
)

// reasonRunsUnread is why a step did not start: without the records the app
// would report that there was nothing to see.
const reasonRunsUnread = "your past conversations could not be read"

var (
	errNoCollector  = errors.New("there is nothing to collect the past runs with")
	errTooManyRuns  = errors.New("the past runs are too much to hand over")
	errStoredSkills = errors.New("the stored list of skills is not one")
	errRunsStopped  = errors.New("stopped while the past runs were collected")
	errOtherFolder  = errors.New("the past runs are of another folder than the confirmed one")
)

type skillRunsIndex struct {
	Version int              `json:"version"`
	Picked  []string         `json:"picked"`
	Runs    []skillruns.Run  `json:"runs"`
	Texts   []string         `json:"texts"`
	Notes   []skillruns.Note `json:"notes"`
	Skills  []indexSkill     `json:"skills"`
	Rules   []indexRule      `json:"rules"`
	NotRead []string         `json:"not_read"`
	// Late is skillruns.Input's: {} when the time for reading was enough.
	Late map[skillruns.Tier]int `json:"late"`
}

type indexSkill struct {
	N       int    `json:"n"`
	Name    string `json:"name"`
	SHA     string `json:"sha"`
	FileSHA string `json:"file_sha"`
	Whose   string `json:"whose"`
	// BoxMayWrite is skillruns.Skill's, as of a rules file.
	BoxMayWrite bool `json:"box_may_write,omitempty"`
}

type indexRule struct {
	N           int    `json:"n"`
	Name        string `json:"name"`
	BoxMayWrite bool   `json:"box_may_write,omitempty"`
}

// skillRunsInput collects the records for a step that takes a source with
// skill_runs; ok is false for every other step. The skills are the stored
// setting's, checked again: a stored row is data.
func (e *CodeExecutor) skillRunsInput(ctx context.Context, cs CodeStep) (in fs.FS, ok bool, err error) {
	var on []string
	if err := json.Unmarshal([]byte(cs.Instance.SourcesOn), &on); err != nil {
		return nil, false, fmt.Errorf("%w: sources on: %v", errChoices, err)
	}
	var need *manifest.SkillRunsNeed
	for _, s := range stepSources(cs.Step, on) {
		if n := cs.App.Manifest.Sources[s].SkillRuns; n != nil {
			need = n
		}
	}
	if need == nil {
		return nil, false, nil
	}
	names, err := StoredSkills(cs.Instance.Params, need.Param)
	if err != nil {
		return nil, false, errStoredSkills
	}
	if e.skillRuns == nil {
		return nil, false, errNoCollector
	}
	got, folder, err := e.skillRuns(ctx, cs.Instance.Project, names)
	// A stop is not a failed read, and nothing is written after one.
	if ctx.Err() != nil {
		return nil, false, errRunsStopped
	}
	if err != nil {
		return nil, false, err
	}
	// The config can change between the check before the step and the read.
	if folder != cs.SkillFolder {
		return nil, false, errOtherFolder
	}
	files, err := skillRunsFiles(names, got)
	if err != nil {
		return nil, false, err
	}
	return files, true, nil
}

// StoredSkills is the list of picked skills that the setting param holds in the
// stored settings (store.Instance.Params); none when it has no answer.
func StoredSkills(params, param string) ([]string, error) {
	have := map[string]any{}
	if strings.TrimSpace(params) != "" {
		if err := json.Unmarshal([]byte(params), &have); err != nil {
			return nil, err
		}
	}
	v, ok := have[param]
	if !ok {
		return []string{}, nil
	}
	return manifest.SkillNames(v)
}

// skillRunsFiles lays out the input: index.json and the bodies beside it.
func skillRunsFiles(picked []string, got skillruns.Input) (fstest.MapFS, error) {
	index := skillRunsIndex{Version: 1, Picked: picked,
		Runs: append([]skillruns.Run{}, got.Runs...), Texts: append([]string{}, slices.Sorted(maps.Keys(got.Texts))...),
		Notes: append([]skillruns.Note{}, got.Notes...), Skills: []indexSkill{}, Rules: []indexRule{},
		NotRead: append([]string{}, got.NotRead...), Late: map[skillruns.Tier]int{}}
	maps.Copy(index.Late, got.Late)
	files := fstest.MapFS{}
	size := 0
	add := func(name string, data []byte) {
		files[name] = &fstest.MapFile{Data: data, Mode: 0o600}
		size += len(data)
	}
	for sha, text := range got.Texts {
		add("texts/"+sha+".md", []byte(text))
	}
	for i, s := range got.Skills {
		index.Skills = append(index.Skills, indexSkill{N: i + 1, Name: s.Name, SHA: s.SHA, FileSHA: s.FileSHA, Whose: s.Whose,
			BoxMayWrite: s.BoxMayWrite})
		if s.SHA != "" {
			add("skills/"+strconv.Itoa(i+1)+".md", []byte(s.Text))
		}
	}
	for i, r := range got.Rules {
		index.Rules = append(index.Rules, indexRule{N: i + 1, Name: r.Name, BoxMayWrite: r.BoxMayWrite})
		add("rules/"+strconv.Itoa(i+1)+".md", []byte(r.Text))
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // the words as they are, and no six bytes for one
	if err := enc.Encode(index); err != nil {
		return nil, err
	}
	add(skillRunsIndexFile, bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	if size > maxSkillRunsBytes {
		return nil, errTooManyRuns
	}
	return files, nil
}

// SkillRunsErrClass is what may be logged of why past runs were not collected:
// never the error's own words, which can hold a path or a skill's name.
func SkillRunsErrClass(err error) string {
	switch {
	case errors.Is(err, errNoCollector):
		return "no collector"
	case errors.Is(err, errTooManyRuns):
		return "too much to hand over"
	case errors.Is(err, apps.ErrNoProject):
		return "the project is gone"
	case errors.Is(err, context.Canceled):
		return "stopped"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	}
	for errors.Unwrap(err) != nil {
		err = errors.Unwrap(err)
	}
	return fmt.Sprintf("%T", err)
}
