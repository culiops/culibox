package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps/state"
)

const (
	// MaxFeedbackAnswers is how many answers one run's snapshot holds: the
	// newest ones.
	MaxFeedbackAnswers = 5000
	// maxFeedbackBytes bounds the snapshot file, written and read back.
	maxFeedbackBytes = 8 << 20
	// feedbackSnapshot is the run's snapshot, kept at runs/<run>/. A step id
	// is a folder name there, so a file named like this cannot collide.
	feedbackSnapshot = "_feedback.json"
	// feedbackFile is its name inside a step's in/_feedback/.
	feedbackFile = "feedback.json"
)

// feedbackAnswer is one answer in the snapshot. It carries no actor: an app
// learns what was answered, not who answered.
type feedbackAnswer struct {
	FindingID string `json:"finding_id"`
	Group     string `json:"group"`
	Answer    string `json:"answer"`
	At        string `json:"at"`
	RunID     string `json:"run_id"`
}

// feedbackDoc is the app-facing contract of in/_feedback/feedback.json.
type feedbackDoc struct {
	Version int              `json:"version"`
	Answers []feedbackAnswer `json:"answers"`
}

// snapshotFeedback reads the instance's answers once, newest first, and keeps
// them as runs/<run>/_feedback.json. Every code step of the run is given this
// one file, so a click made while the run goes reaches the next run.
func (x *run) snapshotFeedback() error {
	list, err := x.r.cfg.Store.FeedbackFor(x.in.ID, MaxFeedbackAnswers)
	if err != nil {
		return err
	}
	list = list[:min(len(list), MaxFeedbackAnswers)]
	doc := feedbackDoc{Version: 1, Answers: make([]feedbackAnswer, 0, len(list))}
	for _, f := range list {
		doc.Answers = append(doc.Answers, feedbackAnswer{FindingID: f.FindingID, Group: f.Group, Answer: f.Answer,
			At: f.At.UTC().Format(time.RFC3339), RunID: f.RunID})
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(b) > maxFeedbackBytes {
		return fmt.Errorf("the feedback snapshot is %d bytes, over %d", len(b), maxFeedbackBytes)
	}
	if err := os.MkdirAll(x.instDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(x.instDir)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join("runs", x.row.ID)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := root.OpenFile(filepath.Join(dir, feedbackSnapshot), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// feedbackInput is the run's snapshot as a step input: a folder holding the
// one file feedback.json. A run whose snapshot was never written (a code step
// run outside a run) has none: ok is false.
func feedbackInput(instDir, runID string) (in fs.FS, ok bool, err error) {
	root, err := os.OpenRoot(instDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	f, err := state.OpenPlain(root, filepath.Join("runs", runID, feedbackSnapshot), maxFeedbackBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFeedbackBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(b) > maxFeedbackBytes {
		return nil, false, state.ErrTooLarge
	}
	return fstest.MapFS{feedbackFile: {Data: b, Mode: 0o600}}, true, nil
}
