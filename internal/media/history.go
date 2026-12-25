package media

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// historyFile keeps the project file from before and after the last changes that dalcy-ui wrote itself: applied plans
// and the agent's direct edits. The on/off switches are not in it.
const historyFile = ".dalcy/ui/history.json"

const (
	historySteps = 20
	historyBytes = maxProjectBytes / 2 // of project files; as base64 in JSON they stay below what readRegular reads
)

const (
	laterChange = editRefusal("The project changed after this change, so undo would lose the newer one. " +
		"Turn single edits off in the list instead.")
	laterRedo   = editRefusal("The project changed after the undo, so redo would lose the newer change.")
	nothingLeft = editRefusal("There is no change to undo or redo.")
)

// projectState is the project file at one revision, with the applied-edits history that belongs to it (nil for none).
type projectState struct {
	Revision string `json:"revision"`
	Project  []byte `json:"project,omitempty"`
	Applied  []byte `json:"applied,omitempty"`
}

// historyStep is one change. The files of After are saved when the change is undone; until then the project has them.
type historyStep struct {
	Before projectState `json:"before"`
	After  projectState `json:"after"`
}

// changeHistory holds the changes, oldest first. The first Done of them are in the project, the rest were undone.
// Pending is set while an undo or redo is written.
type changeHistory struct {
	Steps   []historyStep `json:"steps"`
	Done    int           `json:"done"`
	Pending *pendingStep  `json:"pending,omitempty"`
}

// pendingStep is an undo or redo that is being written: its staged project file, the applied-edits history that belongs
// to that file, and Done from before the step.
type pendingStep struct {
	Staged  string `json:"staged"`
	Applied []byte `json:"applied,omitempty"`
	Done    int    `json:"done"`
}

// loadHistory reads the history file. One that exists but cannot be read is an error, since it may hold a step to finish.
func loadHistory(root *os.Root) (changeHistory, error) {
	var h changeHistory
	b, _, err := readRegular(context.Background(), root, historyFile, 0)
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &h)
	}
	if err == nil && (h.Done < 0 || h.Done > len(h.Steps)) {
		err = errors.New("it names a step it does not hold")
	}
	if err != nil {
		return h, fmt.Errorf("the undo history could not be read; move %s away to go on without it: %w", historyFile, err)
	}
	return h, nil
}

// settleHistory finishes an undo or redo that stopped halfway, or takes it back. The step happened if its staged file
// is gone, renamed over the project: later saves of the project do not change that answer. The caller holds a.writes,
// or no session has started.
func settleHistory(root *os.Root) error {
	h, err := loadHistory(root)
	if err != nil || h.Pending == nil {
		return err
	}
	p := h.Pending
	h.Pending = nil
	if _, err := root.Lstat(p.Staged); errors.Is(err, os.ErrNotExist) {
		if err := replaceUIFile(root, appliedFile, p.Applied); err != nil {
			return err
		}
		return writeHistory(root, h)
	}
	h.Done = p.Done
	if err := writeHistory(root, h); err != nil {
		return err
	}
	if strings.HasPrefix(p.Staged, stagedPrefix) {
		_ = root.Remove(p.Staged)
	}
	return nil
}

// readHistory reads the history as the project at revision live has it. The history is written before the project file,
// so a change that stopped between the two is a step on the wrong side, or one that never happened.
func readHistory(root *os.Root, live string) (changeHistory, error) {
	h, err := loadHistory(root)
	if err != nil {
		return h, err
	}
	if h.Done > 0 && h.Steps[h.Done-1].Before.Revision == live {
		h.Done--
		if h.Steps[h.Done].After.Project == nil {
			h.Steps = h.Steps[:h.Done]
		}
	} else if h.Done < len(h.Steps) && h.Steps[h.Done].After.Revision == live {
		h.Done++
	}
	return h, nil
}

// writeHistory saves the newest steps that fit, beside the pending one.
func writeHistory(root *os.Root, h changeHistory) error {
	size := 0
	if h.Pending != nil {
		size = len(h.Pending.Applied)
	}
	for i := len(h.Steps) - 1; i >= 0; i-- {
		for _, s := range []projectState{h.Steps[i].Before, h.Steps[i].After} {
			size += len(s.Project) + len(s.Applied)
		}
		if len(h.Steps)-i > historySteps || size > historyBytes {
			h.Steps, h.Done = h.Steps[i+1:], max(0, h.Done-i-1)
			if p := h.Pending; p != nil {
				h.Pending = &pendingStep{Staged: p.Staged, Applied: p.Applied, Done: max(0, p.Done-i-1)}
			}
			break
		}
	}
	b, err := json.Marshal(h)
	if err == nil && len(b) > maxProjectBytes {
		err = errors.New("the undo history is too large to be read again")
	}
	if err != nil {
		return err
	}
	return replaceUIFile(root, historyFile, b)
}

// replaceUIFile replaces one of dalcy-ui's own files in one step, or removes it when data is nil.
func replaceUIFile(root *os.Root, name string, data []byte) error {
	if data == nil {
		if err := root.Remove(name); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := root.MkdirAll(".dalcy/ui", 0700); err != nil {
		return err
	}
	temp := name + "-" + rand.Text()
	defer func() { _ = root.Remove(temp) }()
	if err := root.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return root.Rename(temp, name)
}

// recordChange saves the change from live to the revision next before it is written, and drops the undone steps. The
// caller holds a.writes and calls back after the write: it restores the history if the project is still live.
func recordChange(root *os.Root, live []byte, next string) (back func(), err error) {
	if err := settleHistory(root); err != nil {
		return nil, err
	}
	applied, _, err := readRegular(context.Background(), root, appliedFile, 0)
	if err != nil {
		applied = nil
	}
	before := projectState{Revision: projectRevision(live), Project: live, Applied: applied}
	h, err := readHistory(root, before.Revision)
	if err != nil {
		return nil, err
	}
	old := changeHistory{Steps: slices.Clone(h.Steps), Done: h.Done}
	h.Steps = append(h.Steps[:h.Done], historyStep{Before: before, After: projectState{Revision: next}})
	h.Done++
	return func() {
		if now, _, err := projectBytes(root); err == nil && projectRevision(now) == before.Revision {
			_ = writeHistory(root, old)
		}
	}, writeHistory(root, h)
}

// stepHistory undoes the last change, or redoes the one undone last. It writes only while the project file is exactly
// the one that change, or its undo, left, so nothing newer is lost.
func (a *App) stepHistory(s *server.Session, req editRequest) error {
	ctx := s.Context()
	a.writes.Lock()
	defer a.writes.Unlock()
	owner := a.owner(s)
	if owner == nil {
		return errors.New("the session does not run")
	}
	var h, old changeHistory
	var target projectState
	var mode os.FileMode
	err := a.inRoot(func(root *os.Root) error {
		if err := settleHistory(root); err != nil {
			return err
		}
		live, m, err := projectBytes(root)
		if err != nil {
			return err
		}
		mode = m
		if projectRevision(live) != req.Revision {
			return errProjectChanged
		}
		if h, err = readHistory(root, req.Revision); err != nil {
			return err
		}
		old = changeHistory{Steps: slices.Clone(h.Steps), Done: h.Done}
		if req.Action == "redo" {
			if h.Done == len(h.Steps) {
				return nothingLeft
			}
			if h.Steps[h.Done].Before.Revision != req.Revision {
				return laterRedo
			}
			target = h.Steps[h.Done].After
			h.Done++
			return nil
		}
		if h.Done == 0 {
			return nothingLeft
		}
		h.Done--
		step := &h.Steps[h.Done]
		if step.After.Revision != req.Revision {
			return laterChange
		}
		target, step.After.Project = step.Before, live
		step.After.Applied, _, err = readRegular(ctx, root, appliedFile, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	if projectRevision(target.Project) != target.Revision {
		return editRefusal("The saved project file from that change is damaged.")
	}
	answer := a.checkCopy(ctx, s, target.Project)
	if answer.err != "" {
		return editRefusal("dalcy refuses this change: " + answer.err)
	}
	err = a.inRoot(func(root *os.Root) error {
		temp := stagedPrefix + rand.Text()
		staged, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		named := false // while the history names the staged file, it stays: it tells that the rename did not happen
		defer func() {
			if !named {
				_ = root.Remove(temp)
			}
		}()
		_, err = staged.Write(target.Project)
		if err = errors.Join(err, staged.Chmod(mode), staged.Close()); err != nil {
			return err
		}
		h.Pending = &pendingStep{Staged: temp, Applied: target.Applied, Done: old.Done}
		if err := writeHistory(root, h); err != nil {
			return err
		}
		named = true
		if err := a.interrupted("listed"); err != nil {
			return err
		}
		current, _, err := projectBytes(root)
		if err == nil && projectRevision(current) != req.Revision {
			err = errProjectChanged
		}
		if err == nil {
			err = root.Rename(temp, projectFile)
		}
		if err != nil {
			failed := writeHistory(root, old)
			named = failed != nil
			return errors.Join(err, failed)
		}
		if err := a.interrupted("written"); err != nil {
			return err
		}
		return settleHistory(root)
	})
	if err != nil {
		return err
	}
	owner.commitProject(target.Revision, answer)
	return nil
}
