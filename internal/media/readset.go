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

// A preview's record binds a plan card to the files its preview read (design section 3.4). The read set is every
// file of the folder opened while the preview job ran, seen through inotify IN_OPEN on every directory of the folder;
// inotify names the real file, so a file reached through a symlink is recorded under its real path. The link table is
// every symlink of the folder with its text. The digest is SHA-256 over each read-set path with its file's SHA-256,
// then each link with its text. Apply runs only while the recorded read set and the current link table still give
// the recorded digest.
type record struct {
	files  []string // the read set, relative to the folder, sorted
	skip   string   // the job's output folder, relative to the folder: left out of the watches and the link table
	digest string
	links  map[string]string
}

// changed is every inotify event that changes a file that may be in the read set.
const changed = unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_DELETE |
	unix.IN_CREATE | unix.IN_CLOSE_WRITE

// recorder watches every directory of the folder but the output folder for one preview job.
type recorder struct {
	folder, skip string
	ignoreRead   map[string]bool // app-owned draft output paths served while the next segment renders
	ignorePrefix []string        // app-owned output paths that are never media inputs
	inputs       map[string]bool // files the project names, never ignored as dalcy's or a watcher's; nil when not known
	fd           int
	dirs         map[int]string // watch descriptor to directory, relative to the folder
	links        map[string]string
	read         map[string]bool // files opened while they held what they held before the job: the inputs
}

// watch takes the link table and starts the watches before the job starts. It fails when a directory of the folder
// cannot be watched (unreadable, or the watch limit reached), and the preview is then not made.
func watch(folder, skip string, ignoreRead ...string) (*recorder, error) {
	links, err := linkTable(folder, skip)
	if err != nil {
		return nil, err
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("dalcy-ui cannot watch the folder: %w", err)
	}
	ignored := make(map[string]bool, len(ignoreRead))
	for _, p := range ignoreRead {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("dalcy-ui cannot ignore an unsafe previous artifact path")
		}
		ignored[clean] = true
	}
	prefixes := []string{}
	for _, p := range ignoreRead {
		if !strings.HasSuffix(p, string(filepath.Separator)) {
			continue
		}
		clean := filepath.Clean(strings.TrimSuffix(p, string(filepath.Separator)))
		if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			_ = unix.Close(fd)
			return nil, errors.New("dalcy-ui cannot ignore an unsafe previous artifact path")
		}
		prefixes = append(prefixes, clean+string(filepath.Separator))
		delete(ignored, clean)
	}
	r := &recorder{folder: folder, skip: skip, ignoreRead: ignored, ignorePrefix: prefixes, fd: fd,
		dirs: map[int]string{}, links: links, read: map[string]bool{}}
	err = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(folder, p) // p is under folder
		switch {
		case err != nil:
			return fmt.Errorf("dalcy-ui cannot watch %s: %w", rel, err)
		case !d.IsDir():
			return nil
		case rel == skip:
			return filepath.SkipDir
		}
		wd, err := unix.InotifyAddWatch(fd, p, unix.IN_OPEN|changed|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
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

// drain reads every queued event and returns, by path, the events each file got. A file opened before the job made
// it (created or moved it in) is an input, in r.read; one made first is an output. A queue overflow is an error: some
// events were lost, so the read set is not known.
func (r *recorder) drainContext(ctx context.Context) (map[string]uint32, error) {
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
				return nil, errors.New("inotify's queue overflowed, so dalcy-ui does not know every file the preview read")
			}
			if dir, ok := r.dirs[int(ev.Wd)]; ok && name != "" && ev.Mask&unix.IN_ISDIR == 0 {
				p := filepath.Join(dir, name)
				ignored := r.ignoreRead[p] || !r.inputs[p] && (watcherFile(p) || r.inputs != nil && dalcyTemp(p))
				for _, prefix := range r.ignorePrefix {
					ignored = ignored || strings.HasPrefix(p, prefix)
				}
				if ignored {
					got[p] |= ev.Mask
					continue
				}
				if ev.Mask&unix.IN_OPEN != 0 && got[p]&(unix.IN_CREATE|unix.IN_MOVED_TO) == 0 {
					r.read[p] = true
				}
				got[p] |= ev.Mask
			}
		}
	}
}

// finish turns the job's events into the preview's record once the job ended. It hashes the read set and reads the
// events again, so a change to an input (rewritten, replaced by a rename, removed) before hashing ended, a changed link
// table or an overflow throws the preview away: the error says why.
func (r *recorder) finish(cache *hashCache) (record, error) {
	return r.finishContext(context.Background(), cache)
}

func (r *recorder) finishContext(ctx context.Context, cache *hashCache) (record, error) {
	got, err := r.drainContext(ctx)
	if err != nil {
		return record{}, err
	}
	rec := record{skip: r.skip, links: maps.Clone(r.links)}
	for p, m := range got {
		if err := ctx.Err(); err != nil {
			return record{}, err
		}
		if !r.read[p] {
			continue // an output, or a file the job did not open
		}
		if fi, err := os.Lstat(filepath.Join(r.folder, p)); m&changed != 0 || err != nil || !fi.Mode().IsRegular() {
			return record{}, fmt.Errorf("%s changed while the preview ran", p)
		}
		rec.files = append(rec.files, p)
	}
	slices.Sort(rec.files)
	if rec.digest, err = digestContext(ctx, r.folder, rec.files, r.links, cache); err != nil {
		return record{}, err
	}
	after, err := r.drainContext(ctx)
	if err != nil {
		return record{}, err
	}
	for _, p := range rec.files {
		if err := ctx.Err(); err != nil {
			return record{}, err
		}
		if after[p]&changed != 0 {
			return record{}, fmt.Errorf("%s changed while dalcy-ui read it", p)
		}
	}
	links, err := linkTableContext(ctx, r.folder, r.skip)
	if err != nil {
		return record{}, err
	}
	if !maps.Equal(links, r.links) {
		return record{}, errors.New("a link in the folder changed while the preview ran")
	}
	return rec, nil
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
		case err != nil:
			return fmt.Errorf("dalcy-ui cannot read %s: %w", rel, err)
		case d.IsDir() && rel == skip:
			return filepath.SkipDir
		case d.Type()&fs.ModeSymlink == 0:
			return nil
		}
		text, err := os.Readlink(p)
		links[rel] = text
		return err
	})
	return links, err
}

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
