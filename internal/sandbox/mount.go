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

// openChildDir opens name inside parent without following a symlink. It must be a directory owned by this user. When
// it is missing and create is set, it is made with mode 0700.
func openChildDir(parent *os.File, name string, create bool) (*os.File, error) {
	pfd := int(parent.Fd())
	var st unix.Stat_t
	err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) && create {
		if err := unix.Mkdirat(pfd, name, 0o700); err != nil {
			return nil, refuse(name, err.Error())
		}
		err = unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err != nil {
		return nil, refuse(name, err.Error())
	}
	switch {
	case st.Mode&unix.S_IFMT == unix.S_IFLNK:
		return nil, refuse(name, name+" is a symlink")
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return nil, refuse(name, name+" is not a directory")
	case int(st.Uid) != os.Getuid():
		return nil, refuse(name, name+" is not owned by this user")
	}
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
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
