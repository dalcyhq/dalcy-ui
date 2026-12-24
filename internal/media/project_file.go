package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// maxProjectBytes bounds the project file and the applied-edits history, which every session keeps in memory.
const maxProjectBytes = 16 << 20

// readRegular reads name, a regular file of at most maxProjectBytes, through root. It opens without waiting, so a pipe
// is refused, and it stops when ctx ends or when a file that grows passes the limit.
func readRegular(ctx context.Context, root *os.Root, name string, flags int) ([]byte, os.FileInfo, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|flags, 0)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	return readOpened(ctx, f, name)
}

func readOpened(ctx context.Context, f *os.File, name string) ([]byte, os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s must be a regular file", name)
	}
	tooLarge := fmt.Errorf("%s is larger than %d MiB", name, maxProjectBytes>>20)
	if info.Size() > maxProjectBytes {
		return nil, nil, tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, r: f}, maxProjectBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxProjectBytes {
		return nil, nil, tooLarge
	}
	return data, info, nil
}

type fileState int

const (
	fileUnknown fileState = iota // not looked at yet
	fileAbsent
	fileUnreadable
	fileRead
)

// fileStamp changes with a write to a file and when another file takes its place. The zero stamp is no file's.
type fileStamp struct {
	dev, ino          uint64
	size, mtime, ctim int64
}

// snapshot is a file as one look found it.
type snapshot struct {
	state fileState
	msg   string // why it is unreadable
	data  []byte
	sum   string // the SHA-256 of data
	stamp fileStamp
}

// key is equal for two looks that found the same content or the same problem.
func (f snapshot) key() string { return fmt.Sprintf("%d %s%s", f.state, f.sum, f.msg) }

func unreadable(name string, err error) snapshot {
	return snapshot{state: fileUnreadable, msg: fmt.Sprintf("dalcy-ui cannot read %s: %s", name, err)}
}

// statFile gives the state and the stamp of name without opening it. Only a name that does not exist is absent: a link
// to nothing is unreadable.
func statFile(root *os.Root, name string) snapshot {
	if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return snapshot{state: fileAbsent}
	} else if err != nil {
		return unreadable(name, err)
	}
	info, err := root.Stat(name)
	if err != nil {
		return unreadable(name, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return unreadable(name, errors.New("it must be a regular file"))
	}
	return snapshot{state: fileRead, stamp: stampOf(st)}
}

func stampOf(st *syscall.Stat_t) fileStamp {
	return fileStamp{dev: uint64(st.Dev), ino: st.Ino, size: st.Size, //nolint:unconvert // Dev's type differs
		mtime: st.Mtim.Nano(), ctim: st.Ctim.Nano()} // between architectures
}

// watchedFile is a file the owner looks at again and again.
type watchedFile struct {
	name   string
	now    snapshot
	readAt time.Time
}

// look returns the file as it is and whether this look read it. It reads when the stamp changed, when the last read is
// older than every, or when force is set. ok is false when the file changed or was replaced while it was read; the
// snapshot then says nothing.
func (w *watchedFile) look(ctx context.Context, root *os.Root, force bool, every time.Duration) (next snapshot, read, ok bool) {
	before := statFile(root, w.name)
	if before.state != fileRead {
		return before, true, true
	}
	if !force && before.stamp == w.now.stamp && time.Since(w.readAt) < every {
		return w.now, false, true
	}
	data, info, err := readRegular(ctx, root, w.name, 0)
	if after := statFile(root, w.name); after.stamp != before.stamp {
		return snapshot{}, true, false
	}
	if err != nil {
		next = unreadable(w.name, err)
		next.stamp = before.stamp
		return next, true, true
	}
	if st, found := info.Sys().(*syscall.Stat_t); !found || stampOf(st) != before.stamp {
		return snapshot{}, true, false
	}
	return snapshot{state: fileRead, data: data, sum: projectRevision(data), stamp: before.stamp}, true, true
}
