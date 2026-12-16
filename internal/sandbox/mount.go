package sandbox

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// RefusedError reports a mount source the launcher will not hand to bubblewrap. No process starts after it.
type RefusedError struct {
	Path   string
	Reason string
}

func (e *RefusedError) Error() string { return fmt.Sprintf("sandbox refused %s: %s", e.Path, e.Reason) }

func refuse(path, reason string) error { return &RefusedError{Path: path, Reason: reason} }

// openDir opens an absolute directory path one part at a time from "/", refusing a symlink at every part, and checks
// that the opened directory is the one a stat of the path finds. bubblewrap then mounts the descriptor, so a path
// swapped after the check is not what gets mounted.
func openDir(path string) (*os.File, error) {
	if !strings.HasPrefix(path, "/") {
		return nil, refuse(path, "not an absolute path without . or ..")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for _, p := range parts {
		if p == "." || p == ".." || (p == "" && path != "/") {
			return nil, refuse(path, "not an absolute path without . or ..")
		}
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for i, p := range parts {
		if p == "" {
			break
		}
		flags := unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if i == len(parts)-1 {
			flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		}
		next, err := unix.Openat(fd, p, flags, 0)
		_ = unix.Close(fd)
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return nil, refuse(path, "a symlink or a file is part of the path")
		}
		if err != nil {
			return nil, refuse(path, err.Error())
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), path)
	var opened, named unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := unix.Stat(path, &named); err != nil || named.Dev != opened.Dev || named.Ino != opened.Ino {
		_ = f.Close()
		return nil, refuse(path, "the directory changed while it was checked")
	}
	return f, nil
}

// openChild opens name inside parent without following a symlink. It must be a directory (dir) or a regular file owned
// by this user. A missing directory is made with mode 0700 when create is set.
func openChild(parent *os.File, name string, dir, create bool) (*os.File, error) {
	pfd := int(parent.Fd())
	// A directory to create is made first. When the name exists already, made by a run starting at the same moment or
	// placed there as anything else, the checks below decide.
	if dir && create {
		if err := unix.Mkdirat(pfd, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, refuse(name, err.Error())
		}
	}
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, refuse(name, err.Error())
	}
	kind, flags := uint32(unix.S_IFREG), unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC
	if dir {
		kind, flags = unix.S_IFDIR, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC
	}
	switch {
	case st.Mode&unix.S_IFMT == unix.S_IFLNK:
		return nil, refuse(name, name+" is a symlink")
	case st.Mode&unix.S_IFMT != kind && dir:
		return nil, refuse(name, name+" is not a directory")
	case st.Mode&unix.S_IFMT != kind:
		return nil, refuse(name, name+" is not a regular file")
	case int(st.Uid) != os.Getuid():
		return nil, refuse(name, name+" is not owned by this user")
	}
	fd, err := unix.Openat(pfd, name, flags, 0)
	if err != nil {
		return nil, refuse(name, err.Error())
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || opened.Ino != st.Ino || opened.Dev != st.Dev {
		_ = unix.Close(fd)
		return nil, refuse(name, name+" changed while it was checked")
	}
	return os.NewFile(uintptr(fd), name), nil
}

// openModelFile opens one configured model file without following a link. Model data may be owned by the system
// package manager, so unlike writable project files it does not need to belong to the current user.
func openModelFile(parent *os.File, name string) (*os.File, error) {
	pfd := int(parent.Fd())
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, refuse(name, err.Error())
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil, refuse(name, name+" is a symlink")
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, refuse(name, name+" is not a regular file")
	}
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, refuse(name, err.Error())
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || opened.Ino != st.Ino || opened.Dev != st.Dev {
		_ = unix.Close(fd)
		return nil, refuse(name, name+" changed while it was checked")
	}
	return os.NewFile(uintptr(fd), name), nil
}
