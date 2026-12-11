package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

func (in *instance) deleteProject(w http.ResponseWriter, id string, state projectState) {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id || filepath.IsAbs(id) {
		http.Error(w, "Choose a project folder.", http.StatusBadRequest)
		return
	}
	if !slices.ContainsFunc(state.Projects, func(p projectEntry) bool { return p.ID == id }) {
		http.Error(w, "Project not found.", http.StatusNotFound)
		return
	}
	if in.demo && id == in.startup {
		http.Error(w, "The demo project cannot be deleted.", http.StatusConflict)
		return
	}
	if id == in.startup {
		http.Error(w, "This project is the one the server starts from.", http.StatusConflict)
		return
	}
	active := id == in.active
	if active && in.project.Busy() {
		http.Error(w, "Wait for the current job or agent turn to finish.", http.StatusConflict)
		return
	}
	if err := in.moveProjectToTrash(id); err != nil {
		http.Error(w, "Could not move the project to the trash: "+err.Error(), http.StatusConflict)
		return
	}
	if active {
		in.openAfterDelete(state.Projects, id)
	}
	in.publishProjects()
	w.WriteHeader(http.StatusNoContent)
}

func (in *instance) moveProjectToTrash(id string) error {
	root, err := filepath.Abs(in.projectsRoot)
	if err != nil {
		return err
	}
	project := filepath.Join(root, id)
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		return err
	}
	if root == "/" || filepath.Base(root) == "trash" || real != project || filepath.Dir(real) != root {
		return errors.New("the project must be a direct child of the projects folder")
	}

	// Rename through directory descriptors so replacing a path with a symlink cannot redirect the move.
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	state, err := unix.Openat2(unix.AT_FDCWD, filepath.Dir(root),
		&unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(state) }()
	fd, err := unix.Openat(state, filepath.Base(root), flags, 0)
	if err != nil {
		return err
	}
	projects := os.NewFile(uintptr(fd), root)
	defer func() { _ = projects.Close() }()
	rootInfo, err := projects.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(in.projectsInfo, rootInfo) {
		return errors.New("the projects folder changed since the server started")
	}
	var info unix.Stat_t
	if err := unix.Fstatat(fd, id, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("the project is not a directory")
	}
	if err := unix.Mkdirat(state, "trash", 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	trash, err := unix.Openat(state, "trash", flags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(trash) }()
	name := fmt.Sprintf("%s-%s-%s", id[:min(len(id), 200)], time.Now().UTC().Format("20060102T150405Z"), randHex(8))
	return unix.Renameat2(fd, id, trash, name, unix.RENAME_NOREPLACE)
}

func (in *instance) openAfterDelete(entries []projectEntry, deleted string) {
	for _, entry := range entries {
		if entry.ID == deleted {
			continue
		}
		root, err := in.openProject(entry.ID)
		if err != nil {
			continue
		}
		app, err := in.build(filepath.Join(in.projectsRoot, entry.ID))
		if err == nil {
			in.activate(root, app, entry.ID, false)
			return
		}
		_ = root.Close()
	}
	in.activate(nil, emptyProjectApp(), "", false)
}
