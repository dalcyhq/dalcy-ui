package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dalcyhq/dalcy-ui/internal/server"
	"golang.org/x/sys/unix"
)

const draftCacheVersion = 1
const draftCacheRoot = ".dalcy/ui/draft-cache"
const draftCacheManifestLimit = 2 << 20

var draftCacheLocks sync.Map // project folder to chan struct{}

type draftCacheSettings struct {
	Version  int      `json:"version"`
	Revision string   `json:"revision"`
	Frames   int      `json:"frames"`
	FPS      int      `json:"fps"`
	Args     []string `json:"args"`
	Runner   string   `json:"runner"`
}

type draftCacheManifest struct {
	Settings draftCacheSettings `json:"settings"`
	Readset  draftCacheReadset  `json:"readset"`
	Artifact string             `json:"artifact"`
	SHA256   string             `json:"sha256"`
	Size     int64              `json:"size"`
}

type draftCacheReadset struct {
	Files  []string          `json:"files"`
	Skip   string            `json:"skip"`
	Digest string            `json:"digest"`
	Links  map[string]string `json:"links"`
}

func cachedReadset(rec record) draftCacheReadset {
	return draftCacheReadset{Files: slices.Clone(rec.files), Skip: rec.skip, Digest: rec.digest,
		Links: maps.Clone(rec.links)}
}

func (r draftCacheReadset) record() record {
	return record{files: slices.Clone(r.Files), skip: r.Skip, digest: r.Digest, links: maps.Clone(r.Links)}
}

func (a *App) draftSettings(j *Job, args []string) (draftCacheSettings, bool) {
	if j.Kind != "draft" || j.Plan != "" || j.Revision == "" || len(args) == 0 {
		return draftCacheSettings{}, false
	}
	identity, ok := a.run.(interface{ CacheIdentity() string })
	if !ok || identity.CacheIdentity() == "" {
		return draftCacheSettings{}, false
	}
	return draftCacheSettings{Version: draftCacheVersion, Revision: j.Revision, Frames: j.To - j.From,
		FPS: j.FPS, Args: slices.Clone(args), Runner: identity.CacheIdentity()}, true
}

func (a *App) loadDraftCache(ctx context.Context, s *server.Session, j *Job, args []string) (string, bool) {
	unlock, err := lockDraftCache(ctx, a.folder)
	if err != nil {
		return "", false
	}
	defer unlock()
	settings, ok := a.draftSettings(j, args)
	if !ok || settings.FPS < 0 || !a.holds(settings.Revision) || ctx.Err() != nil {
		return "", false
	}
	manifest, err := a.readDraftManifest(ctx)
	if err != nil {
		return "", false
	}
	if manifest.Settings.Version != settings.Version || manifest.Settings.Revision != settings.Revision ||
		manifest.Settings.Frames != settings.Frames || manifest.Settings.FPS != settings.FPS ||
		manifest.Settings.Runner != settings.Runner || !slices.Equal(manifest.Settings.Args, settings.Args) ||
		manifest.Size < 1 || manifest.Artifact != "draft.mp4" ||
		len(manifest.SHA256) != sha256.Size*2 || !manifest.Readset.record().stillContext(ctx, a.folder, &a.hashes) ||
		!a.holds(settings.Revision) {
		return "", false
	}
	accepted := false
	defer func() {
		if !accepted {
			_ = a.remove(j.dir)
		}
	}()
	digest, err := a.copyCachedDraft(ctx, j.dir, manifest)
	if err != nil || digest != manifest.SHA256 || !a.holds(settings.Revision) {
		return "", false
	}
	if !manifest.Readset.record().stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) ||
		ctx.Err() != nil {
		return "", false
	}
	url, err := s.Register(filepath.Join(j.dir, "draft.mp4"))
	if err != nil {
		return "", false
	}
	accepted = true
	return url, true
}

func (a *App) saveDraftCache(ctx context.Context, j *Job, args []string, rec record, source string) error {
	unlock, err := lockDraftCache(ctx, a.folder)
	if err != nil {
		return err
	}
	defer unlock()
	settings, ok := a.draftSettings(j, args)
	if !ok || settings.FPS < 0 || !rec.stillContext(ctx, a.folder, &a.hashes) ||
		!a.holds(settings.Revision) || ctx.Err() != nil {
		return errors.New("draft inputs could not be verified for caching")
	}
	rel, err := filepath.Rel(a.folder, source)
	if err != nil || !filepath.IsAbs(source) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("draft artifact is outside the project folder")
	}
	if err := func() error {
		cacheDir, err := openProjectDir(a.folder, draftCacheRoot, true)
		if err != nil {
			return err
		}
		defer func() { _ = unix.Close(cacheDir) }()
		return a.inRoot(func(root *os.Root) error {
			input, err := root.Open(rel)
			if err != nil {
				return err
			}
			defer func() { _ = input.Close() }()
			st, err := input.Stat()
			if err != nil || !st.Mode().IsRegular() || st.Size() < 1 {
				return errors.New("dalcy's draft is not a regular non-empty file")
			}
			tmp := "draft-" + randCacheToken() + ".tmp"
			out, err := createAt(cacheDir, tmp)
			if err != nil {
				return err
			}
			defer func() { _ = out.Close(); _ = unix.Unlinkat(cacheDir, tmp, 0) }()
			h := sha256.New()
			copied, err := io.Copy(io.MultiWriter(out, h), contextReader{ctx: ctx, r: input})
			if err != nil {
				return err
			}
			if copied != st.Size() {
				return errors.New("dalcy's draft changed while it was cached")
			}
			if err := out.Sync(); err != nil {
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := unix.Renameat(cacheDir, tmp, cacheDir, "draft.mp4"); err != nil {
				return err
			}
			manifest := draftCacheManifest{Settings: settings, Readset: cachedReadset(rec), Artifact: "draft.mp4",
				SHA256: hex.EncodeToString(h.Sum(nil)), Size: copied}
			data, err := json.Marshal(manifest)
			if err != nil {
				return err
			}
			if len(data) > draftCacheManifestLimit {
				return errors.New("draft read set is too large to cache")
			}
			manifestTmp := "manifest-" + randCacheToken() + ".tmp"
			f, err := createAt(cacheDir, manifestTmp)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close(); _ = unix.Unlinkat(cacheDir, manifestTmp, 0) }()
			if _, err := io.Copy(f, contextReader{ctx: ctx, r: bytes.NewReader(data)}); err != nil {
				return err
			}
			if err := f.Sync(); err != nil {
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return unix.Renameat(cacheDir, manifestTmp, cacheDir, "manifest.json")
		})
	}(); err != nil {
		return err
	}
	if !rec.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) || ctx.Err() != nil {
		return errors.New("project inputs changed while caching the draft")
	}
	return nil
}

func randCacheToken() string { return rand.Text() }

func lockDraftCache(ctx context.Context, folder string) (func(), error) {
	value, _ := draftCacheLocks.LoadOrStore(filepath.Clean(folder), make(chan struct{}, 1))
	lock := value.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *App) readDraftManifest(ctx context.Context) (draftCacheManifest, error) {
	var manifest draftCacheManifest
	dir, err := openProjectDir(a.folder, draftCacheRoot, false)
	if err != nil {
		return manifest, err
	}
	defer func() { _ = unix.Close(dir) }()
	f, err := openAt(dir, "manifest.json", unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return manifest, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > draftCacheManifestLimit {
		return manifest, errors.New("invalid draft cache manifest")
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, r: f}, draftCacheManifestLimit+1))
	if err != nil {
		return manifest, err
	}
	return manifest, json.Unmarshal(data, &manifest)
}

func (a *App) copyCachedDraft(ctx context.Context, jobDir string, manifest draftCacheManifest) (string, error) {
	cacheDir, err := openProjectDir(a.folder, draftCacheRoot, false)
	if err != nil {
		return "", err
	}
	defer func() { _ = unix.Close(cacheDir) }()
	f, err := openAt(cacheDir, "draft.mp4", unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != manifest.Size {
		return "", errors.New("invalid cached draft artifact")
	}
	jobFD, err := openProjectDir(a.folder, jobDir, true)
	if err != nil {
		return "", err
	}
	defer func() { _ = unix.Close(jobFD) }()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := unix.Linkat(cacheDir, "draft.mp4", jobFD, "draft.mp4", 0); err == nil {
		linked, err := openAt(jobFD, "draft.mp4", unix.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			_ = unix.Unlinkat(jobFD, "draft.mp4", 0)
			return "", err
		}
		linkedInfo, statErr := linked.Stat()
		if statErr != nil || !linkedInfo.Mode().IsRegular() || linkedInfo.Size() != manifest.Size {
			_ = linked.Close()
			_ = unix.Unlinkat(jobFD, "draft.mp4", 0)
			return "", errors.New("invalid linked cached draft artifact")
		}
		linkedDigest, hashErr := hashFileContext(ctx, linked)
		_ = linked.Close()
		if hashErr != nil || linkedDigest != manifest.SHA256 {
			_ = unix.Unlinkat(jobFD, "draft.mp4", 0)
			if hashErr != nil {
				return "", hashErr
			}
			return "", errors.New("cached draft changed while it was linked")
		}
		return linkedDigest, nil
	} else if !errors.Is(err, unix.EXDEV) {
		return "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	tmp := "draft-" + randCacheToken() + ".tmp"
	out, err := createAt(jobFD, tmp)
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Close(); _ = unix.Unlinkat(jobFD, tmp, 0) }()
	h := sha256.New()
	copied, err := io.Copy(io.MultiWriter(out, h), contextReader{ctx: ctx, r: f})
	if err != nil {
		return "", err
	}
	if copied != manifest.Size {
		return "", errors.New("cached draft changed while it was copied")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if err := unix.Renameat(jobFD, tmp, jobFD, "draft.mp4"); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFileContext(ctx context.Context, f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func openProjectDir(folder, rel string, create bool) (int, error) {
	fd, err := unix.Open(folder, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(fd) }()
	return openDirAt(fd, rel, create)
}

// openDirAt opens the directory rel below the directory dir without following a link at any part.
func openDirAt(dir int, rel string, create bool) (int, error) {
	fd, err := unix.FcntlInt(uintptr(dir), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." || part == ".." {
			_ = unix.Close(fd)
			return -1, errors.New("invalid cache directory path")
		}
		if create {
			if err := unix.Mkdirat(fd, part, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(fd)
				return -1, err
			}
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

func openAt(dir int, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func createAt(dir int, name string) (*os.File, error) {
	return openAt(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
