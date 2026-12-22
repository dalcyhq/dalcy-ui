package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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
		a.load(s)
	}
	return err
}

// ApplyAgentEdit checks the staged file using the live folder's media paths. It replaces the live file only
// when the stage passes dalcy check and the base revision still holds.
func (a *App) ApplyAgentEdit(ctx context.Context, s *server.Session, revision, path string) (bool, string, error) {
	return a.applyAgentEdit(ctx, s, revision, path, false)
}

// ApplyAgentRemoval is ApplyAgentEdit for a conversation that went through object detection, where only the user's
// review may add or change an edit. It refuses, with a diagnostic, a staged file that is not the live file with some
// ops removed.
func (a *App) ApplyAgentRemoval(ctx context.Context, s *server.Session, revision, path string) (bool, string, error) {
	return a.applyAgentEdit(ctx, s, revision, path, true)
}

func (a *App) applyAgentEdit(ctx context.Context, s *server.Session, revision, path string,
	removalOnly bool) (bool, string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = file.Close() }()
	data, _, err := readProjectFile(file)
	if err != nil {
		return false, "", err
	}
	candidate := projectRevision(data)
	if candidate == revision {
		return false, "", nil
	}
	select {
	case a.queue <- struct{}{}:
		defer func() { <-a.queue }()
	case <-ctx.Done():
		return false, "", ctx.Err()
	}
	if !a.holds(revision) {
		a.load(s)
		return false, "", errProjectChanged
	}
	if removalOnly {
		var live []byte
		err := a.inRoot(func(root *os.Root) (err error) { live, _, err = projectBytes(root); return })
		if err != nil {
			return false, "", err
		}
		if projectRevision(live) != revision {
			a.load(s)
			return false, "", errProjectChanged
		}
		if reason := removalOnlyDiagnostic(live, data); reason != "" {
			return false, reason, nil
		}
	}
	res, err := a.run.RunInto(ctx, sandbox.DalcyRead, a.folder, projectFile, file, "check", "--json")
	if err != nil {
		return false, "", err
	}
	var out checkedProject
	if res.ExitCode != 0 {
		return false, diagnostic(res), nil
	}
	if !out.decode(res) {
		return false, "", errors.New("dalcy check printed an unexpected result")
	}
	if out.Revision != candidate {
		return false, "", errors.New("the staged project changed while dalcy checked it")
	}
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
		a.load(s)
	}
	if err != nil {
		return false, "", err
	}
	a.publishProject(s, a.project(s, out, res.Stdout))
	return true, "", nil
}

func projectBytes(root *os.Root) ([]byte, os.FileMode, error) {
	file, err := root.OpenFile(projectFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = file.Close() }()
	return readProjectFile(file)
}

func readProjectFile(file *os.File) ([]byte, os.FileMode, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s must be a regular file", projectFile)
	}
	data, err := io.ReadAll(file)
	return data, info.Mode().Perm(), err
}

func projectRevision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
