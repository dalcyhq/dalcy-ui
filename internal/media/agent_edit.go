package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

var errProjectChanged = errors.New("the live project changed since the turn began")

// StageAgentEdit copies the requested revision to a private directory before Claude starts a turn.
func (a *App) StageAgentEdit(s *server.Session, revision, path string) error {
	err := a.inRoot(func(root *os.Root) error {
		data, _, err := projectBytes(root)
		if err != nil {
			return err
		}
		if projectRevision(data) != revision {
			return errProjectChanged
		}
		// Replace any entry Claude left at path without opening it.
		staged, err := os.CreateTemp(filepath.Dir(path), ".seed-")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(staged.Name()) }()
		_, err = staged.Write(data)
		if err = errors.Join(err, staged.Close()); err != nil {
			return err
		}
		return os.Rename(staged.Name(), path)
	})
	if errors.Is(err, errProjectChanged) {
		a.kickProject(s)
	}
	return err
}

// ApplyAgentEdit checks the staged file using the live folder's media paths. It replaces the live file only
// when the stage passes dalcy check and the base revision still holds. It returns the revision it wrote, or none and why
// dalcy refused the stage.
func (a *App) ApplyAgentEdit(ctx context.Context, s *server.Session, revision, path string) (string, string, error) {
	return a.applyAgentEdit(ctx, s, revision, path, nil)
}

// ApplyAgentRemoval is ApplyAgentEdit for a conversation that went through object detection, where only the user's
// review may add or change an edit. It refuses, with a diagnostic, a staged file that is not the live file with some
// ops removed.
func (a *App) ApplyAgentRemoval(ctx context.Context, s *server.Session, revision, path string) (string, string, error) {
	return a.applyAgentEdit(ctx, s, revision, path, removalOnlyDiagnostic)
}

// AgentCopyChanged reports whether the agent's copy of the project at path is readable and is not the project at revision.
func (a *App) AgentCopyChanged(ctx context.Context, revision, path string) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	data, _, err := readOpened(ctx, file, projectFile)
	return err == nil && projectRevision(data) != revision
}

// ApplyAgentEditAfterDetection is ApplyAgentEdit for a later turn of such a conversation. It refuses, with a diagnostic, a
// staged file that adds or changes a layer with a matte.
func (a *App) ApplyAgentEditAfterDetection(ctx context.Context, s *server.Session, revision, path string) (string, string, error) {
	return a.applyAgentEdit(ctx, s, revision, path, matteChangeDiagnostic)
}

// uncoveredEdit is what the session's last direct edit did to the mosaics, and the revision it wrote.
type uncoveredEdit struct {
	revision string
	notes    []string
}

// UncoveredNotes says which frames the direct edit that wrote revision left without the mosaic they had.
func (a *App) UncoveredNotes(s *server.Session, revision string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if edit := a.uncovered[s]; edit.revision == revision {
		return edit.notes
	}
	return nil
}

func (a *App) applyAgentEdit(ctx context.Context, s *server.Session, revision, path string,
	refusal func(live, staged []byte) string) (string, string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = file.Close() }()
	data, _, err := readOpened(ctx, file, projectFile)
	if err != nil {
		return "", "", err
	}
	candidate := projectRevision(data)
	if candidate == revision {
		return "", "", nil
	}
	leave, err := a.enter(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer leave()
	a.writes.Lock()
	defer a.writes.Unlock()
	if !a.holds(revision) {
		a.kickProject(s)
		return "", "", errProjectChanged
	}
	var live []byte
	if err := a.inRoot(func(root *os.Root) (err error) { live, _, err = projectBytes(root); return }); err != nil {
		return "", "", err
	}
	if projectRevision(live) != revision {
		a.kickProject(s)
		return "", "", errProjectChanged
	}
	if refusal != nil {
		if reason := refusal(live, data); reason != "" {
			return "", reason, nil
		}
	}
	res, err := a.run.RunInto(ctx, sandbox.DalcyRead, a.folder, projectFile, file, "check", "--json")
	if err != nil {
		return "", "", err
	}
	var out checkedProject
	if res.ExitCode != 0 {
		return "", diagnostic(res), nil
	}
	if !out.decode(res) {
		return "", "", errors.New("dalcy check printed an unexpected result")
	}
	if out.Revision != candidate {
		return "", "", errors.New("the staged project changed while dalcy checked it")
	}
	owner := a.owner(s)
	if owner == nil {
		return "", "", errors.New("the session does not run")
	}
	a.mu.Lock()
	liveCheck := a.projects[s].Check
	if a.projects[s].revision != revision {
		liveCheck = nil // the notes then say that the mosaics could not be checked
	}
	a.mu.Unlock()
	notes := uncoveredNotes(live, liveCheck, data, res.Stdout)
	err = a.inRoot(func(root *os.Root) error {
		_, mode, err := projectBytes(root)
		if err != nil {
			return err
		}
		temp := ".dalcy-edit-" + rand.Text()
		staged, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		defer func() { _ = root.Remove(temp) }()
		_, err = staged.Write(data)
		if err = errors.Join(err, staged.Chmod(mode), staged.Close()); err != nil {
			return err
		}
		live, _, err := projectBytes(root)
		if err != nil {
			return err
		}
		if projectRevision(live) != revision {
			return errProjectChanged
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		back, err := recordChange(root, live, candidate)
		if err != nil {
			return err
		}
		defer back()
		if err := saveApplied(root, live, data); err != nil {
			return err
		}
		if err := root.Rename(temp, projectFile); err != nil {
			return err
		}
		// The checked revision still makes a pending record visible if this second write fails.
		_ = commitApplied(root, candidate)
		return nil
	})
	if errors.Is(err, errProjectChanged) {
		a.kickProject(s)
	}
	if err != nil {
		return "", "", err
	}
	a.mu.Lock()
	a.uncovered[s] = uncoveredEdit{candidate, notes}
	a.mu.Unlock()
	// The edit is written whatever the owner finds: if another program saved since, the owner shows that save.
	owner.commitProject(candidate, checkAnswer{out: out, stdout: res.Stdout})
	return candidate, "", nil
}

func projectBytes(root *os.Root) ([]byte, os.FileMode, error) {
	data, info, err := readRegular(context.Background(), root, projectFile, unix.O_NOFOLLOW)
	if err != nil {
		return nil, 0, err
	}
	return data, info.Mode().Perm(), nil
}

func projectRevision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
