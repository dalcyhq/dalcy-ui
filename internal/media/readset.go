package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const appJobRoot = ".dalcy/ui/jobs"

// A preview's record binds a plan card to the files its preview read (design section 3.4). The read set is what dalcy
// reports as the inputs of the preview, each under its real path. The link table is every symlink of the folder with
// its text. The digest is SHA-256 over each read-set path with its file's SHA-256, then each link with its text. Apply
// runs only while the recorded read set and the current link table still give the recorded digest.
type record struct {
	files  []string // the read set, relative to the folder, sorted
	skip   string   // the job's output folder, relative to the folder: left out of the watches and the link table
	digest string
	links  map[string]string
}

// changed is every inotify event that changes a file that may be in the read set, and replaced every one that puts
// another directory at a path or takes it away.
const (
	replaced = unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_DELETE | unix.IN_CREATE
	changed  = replaced | unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE
)

// recorder watches every directory of the folder but the output folder for changes during one preview job. A watch
// reports a write only under the name it was made with, so the stamps show one made through another hard link.
type recorder struct {
	folder, skip string
	fd           int
	dirs         map[int]string // watch descriptor to directory, relative to the folder
	links        map[string]string
	stamps       map[string]fileStamp // every regular file as it was before the job
}

// watch takes the link table and starts the watches before the job starts. It fails when a directory of the folder
// cannot be watched (unreadable, or the watch limit reached), and the preview is then not made.
func watch(folder, skip string) (*recorder, error) {
	links, err := linkTable(folder, skip)
	if err != nil {
		return nil, err
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("dalcy-ui cannot watch the folder: %w", err)
	}
	r := &recorder{folder: folder, skip: skip, fd: fd, dirs: map[int]string{}, links: links, stamps: map[string]fileStamp{}}
	err = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(folder, p) // p is under folder
		switch {
		case vanished(rel, err):
			return nil
		case err != nil:
			return fmt.Errorf("dalcy-ui cannot watch %s: %w", rel, err)
		case !d.IsDir():
			if fi, err := d.Info(); err == nil { // a file removed meanwhile has no stamp, and is no input that stands
				r.stamps[rel] = regularStamp(fi)
			}
			return nil
		case rel == skip:
			return filepath.SkipDir
		}
		wd, err := unix.InotifyAddWatch(fd, p, changed|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
		if vanished(rel, err) {
			return filepath.SkipDir
		}
		if err != nil {
			return fmt.Errorf("dalcy-ui cannot watch %s: %w", rel, err)
		}
		r.dirs[wd] = rel
		return nil
	})
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return r, nil
}

// close closes the inotify descriptor. runJob, which made the recorder, is its one owner and calls it once.
func (r *recorder) close() { _ = unix.Close(r.fd) }

// drain reads every queued event and returns, by path, the events each file and directory got. A queue overflow is an
// error: some events were lost, so what changed is not known.
func (r *recorder) drain(ctx context.Context) (map[string]uint32, error) {
	got := map[string]uint32{}
	buf := make([]byte, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := unix.Read(r.fd, buf)
		if errors.Is(err, unix.EAGAIN) {
			return got, nil
		}
		if err != nil {
			return nil, fmt.Errorf("dalcy-ui lost track of the folder: %w", err)
		}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			name := strings.TrimRight(string(buf[off+unix.SizeofInotifyEvent:off+unix.SizeofInotifyEvent+int(ev.Len)]),
				"\x00")
			off += unix.SizeofInotifyEvent + int(ev.Len)
			if ev.Mask&unix.IN_Q_OVERFLOW != 0 {
				return nil, errors.New("inotify's queue overflowed, so dalcy-ui does not know every file that changed " +
					"while the preview ran")
			}
			if dir, ok := r.dirs[int(ev.Wd)]; ok && name != "" {
				got[filepath.Join(dir, name)] |= ev.Mask
			}
		}
	}
}

// touched reports whether the events in got changed the file or link p, or replaced a directory above it.
func touched(got map[string]uint32, p string) bool {
	if got[p]&changed != 0 {
		return true
	}
	for dir := filepath.Dir(p); dir != "."; dir = filepath.Dir(dir) {
		if got[dir]&replaced != 0 {
			return true
		}
	}
	return false
}

// finish makes the preview's record once the job ended. inputs are the absolute paths dalcy reported. A change since
// watch to an input, to a link or to a directory above one throws the preview away: the error says why. So the links
// that finish resolves are the ones the job followed, and the bytes it hashes are the ones the job read.
func (r *recorder) finish(ctx context.Context, inputs []string, cache *hashCache) (record, error) {
	rec := record{skip: r.skip, links: maps.Clone(r.links)}
	var err error
	if rec.files, err = r.resolve(inputs); err != nil {
		return record{}, err
	}
	if rec.digest, err = digestContext(ctx, r.folder, rec.files, r.links, cache); err != nil {
		return record{}, err
	}
	links, err := linkTableContext(ctx, r.folder, r.skip)
	if err != nil {
		return record{}, err
	}
	got, err := r.drain(ctx) // last, so it holds every change made before the reads above ended
	if err != nil {
		return record{}, err
	}
	for _, p := range rec.files {
		var now fileStamp
		if fi, err := os.Lstat(filepath.Join(r.folder, p)); err == nil {
			now = regularStamp(fi)
		}
		if touched(got, p) || now == (fileStamp{}) || now != r.stamps[p] {
			return record{}, fmt.Errorf("%s changed while the preview ran", p)
		}
	}
	if !maps.Equal(links, r.links) {
		return record{}, errors.New("a link in the folder changed while the preview ran")
	}
	for p := range r.links {
		if touched(got, p) { // also one that was changed back
			return record{}, errors.New("a link in the folder changed while the preview ran")
		}
	}
	return rec, nil
}

// regularStamp returns the stamp of a regular file, and the zero stamp for anything else.
func regularStamp(fi fs.FileInfo) fileStamp {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() {
		return fileStamp{}
	}
	return stampOf(st)
}

// resolve returns the real paths of inputs, relative to the folder and sorted. A file outside the folder, such as a
// system font, is left out: the record is about the folder.
func (r *recorder) resolve(inputs []string) ([]string, error) {
	folder, err := filepath.EvalSymlinks(r.folder)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range inputs {
		file, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrNotExist) {
			if rel, err := filepath.Rel(r.folder, p); err == nil {
				p = rel
			}
			return nil, fmt.Errorf("%s changed while the preview ran", p)
		}
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(folder, file)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		if strings.HasPrefix(rel, r.skip+string(filepath.Separator)) { // not watched
			return nil, fmt.Errorf("the preview read %s, which is in its own output folder", rel)
		}
		files = append(files, rel)
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// still reports whether the folder still gives the record's digest: its read set as it is now, with the current link
// table.
func (rec record) still(folder string, cache *hashCache) bool {
	return rec.stillContext(context.Background(), folder, cache)
}

func (rec record) stillContext(ctx context.Context, folder string, cache *hashCache) bool {
	links, err := linkTableContext(ctx, folder, rec.skip)
	if err != nil || !maps.Equal(links, rec.links) {
		return false
	}
	d, err := digestContext(ctx, folder, rec.files, links, cache)
	return err == nil && d == rec.digest
}

// linkTable is every symlink of the folder but the output folder, with its link text.
func linkTable(folder, skip string) (map[string]string, error) {
	return linkTableContext(context.Background(), folder, skip)
}

func linkTableContext(ctx context.Context, folder, skip string) (map[string]string, error) {
	links := map[string]string{}
	err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(folder, p) // p is under folder
		switch {
		case vanished(rel, err):
			return nil
		case err != nil:
			return fmt.Errorf("dalcy-ui cannot read %s: %w", rel, err)
		case d.IsDir() && rel == skip:
			return filepath.SkipDir
		case d.Type()&fs.ModeSymlink == 0:
			return nil
		}
		text, err := os.Readlink(p)
		if vanished(rel, err) {
			return nil
		}
		links[rel] = text
		return err
	})
	return links, err
}

// vanished reports whether err says that rel, below the folder, was removed while the folder was walked. dalcy-ui
// removes its own job folders at any time, so a walk skips what is gone. A removed link then differs from the recorded
// link table, and a removed input fails to hash.
func vanished(rel string, err error) bool { return rel != "." && errors.Is(err, fs.ErrNotExist) }

// digest hashes the read set and the link table. Each file is opened through the folder's os.Root.
func digestContext(ctx context.Context, folder string, files []string, links map[string]string, cache *hashCache) (string, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	h := sha256.New()
	for _, p := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sum, err := cache.sumContext(ctx, root, p)
		if err != nil {
			return "", fmt.Errorf("dalcy-ui cannot read %s: %w", p, err)
		}
		_, _ = fmt.Fprintf(h, "file %q %s\n", p, sum)
	}
	names := make([]string, 0, len(links))
	for p := range links {
		names = append(names, p)
	}
	slices.Sort(names)
	for _, p := range names {
		_, _ = fmt.Fprintf(h, "link %q %q\n", p, links[p])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashCache keeps each file's SHA-256 by device, inode, size, modification time and change time.
type hashCache struct {
	mu   sync.Mutex
	sums map[[6]int64]string
}

func (c *hashCache) sumContext(ctx context.Context, root *os.Root, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := root.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	key := [6]int64{int64(st.Dev), int64(st.Ino), st.Size, st.Mtim.Nano(), st.Ctim.Nano()} //nolint:unconvert // Dev's
	// type differs between architectures
	c.mu.Lock()
	sum, ok := c.sums[key]
	c.mu.Unlock()
	if ok {
		return sum, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	sum = hex.EncodeToString(h.Sum(nil))
	c.mu.Lock()
	if c.sums == nil {
		c.sums = map[[6]int64]string{}
	}
	c.sums[key] = sum
	c.mu.Unlock()
	return sum, nil
}
