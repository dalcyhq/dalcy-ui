package media

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/server"
	"golang.org/x/sys/unix"
)

const (
	progressiveCacheRoot       = ".dalcy/ui/progressive-cache"
	progressiveCacheVersion    = 1
	progressiveCacheMaxBytes   = int64(4 << 30)
	progressiveCacheSpareDisk  = int64(10 << 30) // no segment is saved with less disk space than this free
	progressiveManifestMaxSize = 4 << 20
	progressiveCacheMaxEntries = 4096
	progressiveCacheLockWait   = 15 * time.Second
)

var errProgressiveCacheSafety = errors.New("progressive cache input safety check failed")
var errProgressiveCacheFull = errors.New("progressive preview cache reached its size limit")
var errProgressiveCacheDisk = errors.New("the disk is too full to save preview segments")
var errInvalidProgressiveManifest = errors.New("invalid saved preview segment manifest")

const (
	progressiveCacheLookupHit                = "hit"
	progressiveCacheLookupManifestMiss       = "manifest_missing"
	progressiveCacheLookupManifestError      = "manifest_error"
	progressiveCacheLookupManifestBad        = "manifest_invalid"
	progressiveCacheLookupSettings           = "settings_mismatch"
	progressiveCacheLookupReadset            = "readset_mismatch"
	progressiveCacheLookupReadsetLinks       = "readset_links_mismatch"
	progressiveCacheLookupReadsetCheck       = "readset_check_error"
	progressiveCacheLookupReadsetCanceled    = "readset_context_canceled"
	progressiveCacheLookupReadsetMissing     = "readset_file_missing"
	progressiveCacheLookupReadsetDigestCheck = "readset_digest_check_error"
	progressiveCacheLookupReadsetDigest      = "readset_digest_mismatch"
	progressiveCacheLookupRevision           = "revision_changed"
	progressiveCacheLookupRange              = "range_missing"
	progressiveCacheLookupFile               = "file_unavailable"
	progressiveCacheLookupFileInvalid        = "file_invalid"
	progressiveCacheLookupRestore            = "restore_error"
	progressiveCacheLookupIneligible         = "not_eligible"
)

const progressiveCacheUnavailableMessage = "This segment is playable, but it could not be saved; saved sections remain available."
const progressiveCacheFullMessage = "Full preview storage is full (4 GiB). This segment can play now but will need rendering again after reload."
const manualCacheFullMessage = "Saved preview storage reached 4 GiB; this range can play now but needs rendering again later."
const progressiveCacheDiskMessage = "Less than 10 GiB of disk space is free, so this segment was not saved. It can play now but needs rendering again later."

// progressiveCacheWarning says why a rendered segment was not saved; full is the message for the size limit.
func progressiveCacheWarning(err error, full string) string {
	switch {
	case errors.Is(err, errProgressiveCacheFull):
		return full
	case errors.Is(err, errProgressiveCacheDisk):
		return progressiveCacheDiskMessage
	}
	return progressiveCacheUnavailableMessage
}

type progressiveCacheSettings struct {
	Version  int    `json:"version"`
	Revision string `json:"revision"`
	Frames   int    `json:"frames"`
	FPS      int    `json:"fps"`
	Runner   string `json:"runner"`
}

type progressiveCacheSegment struct {
	From   int    `json:"from"`
	To     int    `json:"to"`
	Mode   string `json:"mode"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Key    string `json:"key,omitempty"` // dalcy's key of the render, see carryProgressiveCache
	// Also are other keys whose renders gave these same bytes, as an edit outside a segment's range can.
	Also []string `json:"also,omitempty"`
}

// maxAlsoKeys bounds the other keys a segment remembers.
const maxAlsoKeys = 16

// knownAs adds the keys of an earlier entry for the same file.
func (s *progressiveCacheSegment) knownAs(old progressiveCacheSegment) {
	for _, key := range append([]string{old.Key}, old.Also...) {
		if key != "" && key != s.Key && !slices.Contains(s.Also, key) {
			s.Also = append(s.Also, key)
		}
	}
	s.Also = s.Also[max(len(s.Also)-maxAlsoKeys, 0):]
}

type progressiveCacheManifest struct {
	Settings progressiveCacheSettings  `json:"settings"`
	Readset  draftCacheReadset         `json:"readset"`
	Inputs   string                    `json:"inputs,omitempty"` // the digest of the read set without the project file
	Segments []progressiveCacheSegment `json:"segments"`
	// Parked are saved segments that the project as it is would render otherwise. They are kept so that turning an edit
	// off and on again finds them, and are the first to go when the cache is full.
	Parked []progressiveCacheSegment `json:"parked,omitempty"`
}

// files are all the segments the manifest holds a file for.
func (m progressiveCacheManifest) files() []progressiveCacheSegment {
	return append(slices.Clone(m.Segments), m.Parked...)
}

// park keeps a segment for a later revision; without dalcy's key it could never be told apart, so it is not kept.
func (m *progressiveCacheManifest) park(s progressiveCacheSegment) {
	if s.Key == "" {
		return
	}
	m.Parked = slices.DeleteFunc(m.Parked, func(p progressiveCacheSegment) bool { return p.File == s.File })
	m.Parked = append(m.Parked, s)
	if over := len(m.Segments) + len(m.Parked) - progressiveCacheMaxEntries; over > 0 {
		m.Parked = m.Parked[min(over, len(m.Parked)):]
	}
}

type progressiveCacheRange struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	Size int64  `json:"size"`
	Mode string `json:"mode"`
}

type progressiveCacheListing struct {
	Revision     string                  `json:"revision"`
	Segments     []progressiveCacheRange `json:"segments"`
	LookupReason string                  `json:"lookup_reason"`
}

func (a *App) progressiveCacheConfig(j *Job) (progressiveCacheSettings, bool) {
	identity, ok := a.run.(interface{ CacheIdentity() string })
	if !ok || identity.CacheIdentity() == "" || j.Kind != "draft" || j.Plan != "" || j.Revision == "" ||
		j.ProgramFrames < 1 {
		return progressiveCacheSettings{}, false
	}
	return progressiveCacheSettings{Version: progressiveCacheVersion, Revision: j.Revision, Frames: j.ProgramFrames,
		FPS:    j.FPS,
		Runner: identity.CacheIdentity()}, true
}

// ProgressiveCache lists the saved segments of the loaded project whose files are there in full size. It does not hash
// them, so its time does not grow with what is saved: lookupProgressiveSegment hashes a segment before it is served.
func (a *App) ProgressiveCache(ctx context.Context, s *server.Session) (progressiveCacheListing, error) {
	a.mu.Lock()
	p := a.projects[s]
	job := &Job{Kind: "draft", Progressive: true, Revision: p.revision, FPS: p.fps, ProgramFrames: p.frames}
	ready := p.State == "ready" && p.frames > 0
	a.mu.Unlock()
	listing := progressiveCacheListing{Revision: job.Revision, Segments: []progressiveCacheRange{},
		LookupReason: progressiveCacheLookupIneligible}
	if !ready {
		return listing, nil
	}
	settings, ok := a.progressiveCacheConfig(job)
	if !ok {
		return listing, nil
	}
	unlock, err := lockProgressiveCache(ctx, a.folder)
	if err != nil {
		return listing, err
	}
	defer unlock()
	manifest, reason, err := a.progressiveCacheManifestFor(ctx, job, settings)
	listing.LookupReason = reason
	if err != nil || manifest == nil {
		if err == nil {
			if cleanErr := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); cleanErr != nil {
				return listing, cleanErr
			}
		}
		return listing, err
	}
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		return listing, err
	}
	defer func() { _ = unix.Close(dir) }()
	valid := make([]progressiveCacheSegment, 0, len(manifest.Segments))
	for _, segment := range manifest.Segments {
		if err := ctx.Err(); err != nil {
			return listing, err
		}
		file, err := openAt(dir, segment.File, unix.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		info, statErr := file.Stat()
		_ = file.Close()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != segment.Size {
			continue
		}
		valid = append(valid, segment)
		listing.Segments = append(listing.Segments, progressiveCacheRange{From: segment.From, To: segment.To,
			Size: segment.Size, Mode: segment.Mode})
	}
	if len(valid) != len(manifest.Segments) {
		manifest.Segments = valid
		if err := a.writeProgressiveCacheManifest(ctx, *manifest); err != nil {
			return progressiveCacheListing{Revision: job.Revision, Segments: []progressiveCacheRange{}}, err
		}
		if err := a.removeProgressiveCacheOrphans(ctx, *manifest); err != nil {
			return progressiveCacheListing{Revision: job.Revision, Segments: []progressiveCacheRange{}}, err
		}
	}
	return listing, nil
}

// progressiveCacheManifestFor returns only a verified manifest. A stale input snapshot is cleared and treated as a miss.
func (a *App) progressiveCacheManifestFor(ctx context.Context, j *Job,
	settings progressiveCacheSettings) (*progressiveCacheManifest, string, error) {
	manifest, err := a.readProgressiveCacheManifest(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return nil, progressiveCacheLookupManifestMiss, nil
	}
	if err != nil {
		if errors.Is(err, errInvalidProgressiveManifest) {
			if clearErr := a.clearProgressiveCache(ctx, nil); clearErr != nil {
				return nil, progressiveCacheLookupManifestError,
					fmt.Errorf("saved preview segments could not be reset: %w", clearErr)
			}
			if cleanErr := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); cleanErr != nil {
				return nil, progressiveCacheLookupManifestError,
					fmt.Errorf("saved preview segment files could not be reset: %w", cleanErr)
			}
			return nil, progressiveCacheLookupManifestBad, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			if cleanErr := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); cleanErr != nil {
				return nil, progressiveCacheLookupManifestError, cleanErr
			}
			return nil, progressiveCacheLookupManifestMiss, nil
		}
		return nil, progressiveCacheLookupManifestError,
			fmt.Errorf("saved preview segments could not be checked: %w", err)
	}
	if !validProgressiveCacheManifest(*manifest) {
		if err := a.clearProgressiveCache(ctx, manifest); err != nil {
			return nil, progressiveCacheLookupManifestError,
				fmt.Errorf("saved preview segments could not be reset: %w", err)
		}
		if err := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); err != nil {
			return nil, progressiveCacheLookupManifestError, err
		}
		return nil, progressiveCacheLookupManifestBad, nil
	}
	if manifest.Settings != settings {
		if !a.holds(settings.Revision) {
			return nil, progressiveCacheLookupRevision, nil // a request for an older project leaves the saved segments
		}
		if carried := a.carryProgressiveCache(ctx, *manifest, settings); carried != nil {
			return carried, progressiveCacheLookupHit, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, progressiveCacheLookupReadsetCanceled, err
		}
		if err := a.clearProgressiveCache(ctx, manifest); err != nil {
			return nil, progressiveCacheLookupManifestError,
				fmt.Errorf("saved preview segments could not be reset: %w", err)
		}
		if err := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); err != nil {
			return nil, progressiveCacheLookupManifestError, err
		}
		return nil, progressiveCacheLookupSettings, nil
	}
	readsetReason := progressiveCacheReadsetReason(ctx, a.folder, manifest.Readset.record(), &a.hashes)
	if readsetReason != "" {
		if err := a.clearProgressiveCache(ctx, manifest); err != nil {
			return nil, progressiveCacheLookupManifestError,
				fmt.Errorf("stale preview segments could not be cleared: %w", err)
		}
		if err := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); err != nil {
			return nil, progressiveCacheLookupManifestError, err
		}
		return nil, readsetReason, nil
	}
	if !a.holds(settings.Revision) {
		if err := a.clearProgressiveCache(ctx, manifest); err != nil {
			return nil, progressiveCacheLookupManifestError,
				fmt.Errorf("stale preview segments could not be cleared: %w", err)
		}
		if err := a.removeProgressiveCacheOrphans(ctx, progressiveCacheManifest{}); err != nil {
			return nil, progressiveCacheLookupManifestError, err
		}
		return nil, progressiveCacheLookupRevision, nil
	}
	return manifest, progressiveCacheLookupHit, nil
}

func progressiveCacheReadsetReason(ctx context.Context, folder string, cached record, hashes *hashCache) string {
	links, err := linkTableContext(ctx, folder, cached.skip)
	if err != nil {
		return progressiveCacheLookupReadsetCheck
	}
	if !maps.Equal(links, cached.links) {
		return progressiveCacheLookupReadsetLinks
	}
	digest, err := digestContext(ctx, folder, cached.files, links, hashes)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return progressiveCacheLookupReadsetCanceled
		}
		if errors.Is(err, os.ErrNotExist) {
			return progressiveCacheLookupReadsetMissing
		}
		return progressiveCacheLookupReadsetDigestCheck
	}
	if digest != cached.digest {
		return progressiveCacheLookupReadsetDigest
	}
	return ""
}

func validProgressiveCacheManifest(m progressiveCacheManifest) bool {
	if m.Settings.Version != progressiveCacheVersion || m.Settings.Revision == "" || m.Settings.Frames < 1 ||
		m.Settings.FPS < 1 ||
		m.Settings.Runner == "" || len(m.Segments)+len(m.Parked) > progressiveCacheMaxEntries {
		return false
	}
	if len(m.Readset.Digest) != sha256.Size*2 || m.Readset.Files == nil || m.Readset.Links == nil {
		return false
	}
	var total int64
	var lastFullTo int
	keys := make(map[string]bool, len(m.Segments))
	for i, segment := range m.Segments {
		if segment.From < 0 || segment.To <= segment.From || segment.To > m.Settings.Frames || segment.Size < 1 ||
			segment.Size > maxProgressiveSegmentBytes || len(segment.SHA256) != sha256.Size*2 ||
			!validProgressiveSegmentName(segment) ||
			segment.Mode != "full" && segment.Mode != "manual" ||
			i > 0 && m.Segments[i-1].From > segment.From {
			return false
		}
		key := fmt.Sprintf("%s:%d:%d", segment.Mode, segment.From, segment.To)
		if keys[key] {
			return false
		}
		keys[key] = true
		if segment.Mode == "full" {
			if segment.From < lastFullTo {
				return false
			}
			lastFullTo = segment.To
		}
		total += segment.Size
		if total > progressiveCacheMaxBytes {
			return false
		}
	}
	for _, segment := range m.Parked {
		total += segment.Size
		if segment.From < 0 || segment.To <= segment.From || segment.Size < 1 || segment.Size > maxProgressiveSegmentBytes ||
			len(segment.SHA256) != sha256.Size*2 || !validProgressiveSegmentName(segment) || segment.Key == "" ||
			total > progressiveCacheMaxBytes {
			return false
		}
	}
	return true
}

func progressiveSegmentMode(j *Job) string {
	if j.Progressive {
		return "full"
	}
	return "manual"
}

func progressiveSegmentName(mode string, from, to int, digest string) string {
	return fmt.Sprintf("segment-%s-%08d-%08d-%s.mp4", mode, from, to, digest[:16])
}

func legacyProgressiveSegmentName(from, to int, digest string) string {
	return fmt.Sprintf("segment-%08d-%08d-%s.mp4", from, to, digest[:16])
}

func validProgressiveSegmentName(segment progressiveCacheSegment) bool {
	if segment.Mode == "full" && segment.File == legacyProgressiveSegmentName(segment.From, segment.To, segment.SHA256) {
		return true
	}
	return segment.File == progressiveSegmentName(segment.Mode, segment.From, segment.To, segment.SHA256)
}

func lockProgressiveCache(ctx context.Context, folder string) (func(), error) {
	unlockLocal, err := lockDraftCache(ctx, folder)
	if err != nil {
		return nil, err
	}
	dir, err := openProjectDir(folder, progressiveCacheRoot, true)
	if err != nil {
		unlockLocal()
		return nil, err
	}
	lock, err := openAt(dir, ".lock", unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		_ = unix.Close(dir)
		unlockLocal()
		return nil, err
	}
	deadline := time.NewTimer(progressiveCacheLockWait)
	defer deadline.Stop()
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() {
				_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
				_ = lock.Close()
				_ = unix.Close(dir)
				unlockLocal()
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = lock.Close()
			_ = unix.Close(dir)
			unlockLocal()
			return nil, err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = lock.Close()
			_ = unix.Close(dir)
			unlockLocal()
			return nil, ctx.Err()
		case <-deadline.C:
			timer.Stop()
			_ = lock.Close()
			_ = unix.Close(dir)
			unlockLocal()
			return nil, errors.New("saved preview cache stayed busy for 15 seconds")
		case <-timer.C:
		}
	}
}

func (a *App) readProgressiveCacheManifest(ctx context.Context) (*progressiveCacheManifest, error) {
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dir) }()
	f, err := openAt(dir, "manifest.json", unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > progressiveManifestMaxSize {
		return nil, fmt.Errorf("%w: invalid metadata", errInvalidProgressiveManifest)
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, r: f}, progressiveManifestMaxSize+1))
	if err != nil {
		return nil, err
	}
	var manifest progressiveCacheManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("%w: invalid contents", errInvalidProgressiveManifest)
	}
	for i := range manifest.Segments {
		if manifest.Segments[i].Mode == "" {
			manifest.Segments[i].Mode = "full"
		}
	}
	if !validProgressiveCacheManifest(manifest) {
		return nil, fmt.Errorf("%w: invalid contents", errInvalidProgressiveManifest)
	}
	return &manifest, nil
}

func (a *App) lookupProgressiveSegment(ctx context.Context, j *Job, settings progressiveCacheSettings,
	jobDir string) (record, bool, string, string, error) {
	unlock, err := lockProgressiveCache(ctx, a.folder)
	if err != nil {
		return record{}, false, "", progressiveCacheLookupManifestError, err
	}
	defer unlock()
	manifest, reason, err := a.progressiveCacheManifestFor(ctx, j, settings)
	if err != nil || manifest == nil {
		return record{}, false, "", reason, err
	}
	entry := -1
	mode := progressiveSegmentMode(j)
	fallback := -1
	for i := range manifest.Segments {
		segment := manifest.Segments[i]
		if segment.From == j.From && segment.To == j.To {
			if segment.Mode == mode {
				entry = i
				break
			}
			if j.ReuseSavedRange && fallback < 0 {
				fallback = i
			}
		}
	}
	if entry < 0 {
		entry = fallback
	}
	readset := manifest.Readset.record()
	if entry < 0 {
		return readset, false, "", progressiveCacheLookupRange, nil
	}
	segment := manifest.Segments[entry]
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		return record{}, false, "", progressiveCacheLookupFile, err
	}
	defer func() { _ = unix.Close(dir) }()
	f, err := openAt(dir, segment.File, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return readset, false, "", progressiveCacheLookupFile, nil
	}
	info, statErr := f.Stat()
	digest, hashErr := hashFileContext(ctx, f)
	_ = f.Close()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() != segment.Size || hashErr != nil ||
		digest != segment.SHA256 {
		manifest.Segments = slices.Delete(manifest.Segments, entry, entry+1)
		if err := a.writeProgressiveCacheManifest(ctx, *manifest); err != nil {
			return record{}, false, "", progressiveCacheLookupManifestError, err
		}
		if err := a.removeProgressiveCacheOrphans(ctx, *manifest); err != nil {
			return record{}, false, "", progressiveCacheLookupManifestError, err
		}
		return readset, false, "", progressiveCacheLookupFileInvalid, nil
	}
	if err := a.linkProgressiveSegment(ctx, segment.File, segment.Size, segment.SHA256, jobDir); err != nil {
		return record{}, false, "", progressiveCacheLookupRestore, err
	}
	if !readset.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
		return record{}, false, "", progressiveCacheLookupReadset,
			fmt.Errorf("%w: project inputs changed while restoring the saved segment", errProgressiveCacheSafety)
	}
	return readset, true, segment.Mode, progressiveCacheLookupHit, nil
}

func (a *App) saveProgressiveSegment(ctx context.Context, j *Job, settings progressiveCacheSettings,
	readset record, source, key string) error {
	unlock, err := lockProgressiveCache(ctx, a.folder)
	if err != nil {
		return err
	}
	defer unlock()
	if !readset.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return fmt.Errorf("%w: project inputs changed before the segment could be saved", errProgressiveCacheSafety)
	}
	manifest, _, err := a.progressiveCacheManifestFor(ctx, j, settings)
	if err != nil {
		return err
	}
	if manifest == nil {
		manifest = &progressiveCacheManifest{Settings: settings, Readset: cachedReadset(readset), Segments: []progressiveCacheSegment{}}
	}
	if err := a.removeProgressiveCacheOrphans(ctx, *manifest); err != nil {
		return err
	}
	if !maps.Equal(manifest.Readset.Links, readset.links) {
		return fmt.Errorf("%w: project links changed between saved preview segments", errProgressiveCacheSafety)
	}
	files := slices.Clone(manifest.Readset.Files)
	files = append(files, readset.files...)
	slices.Sort(files)
	files = slices.Compact(files)
	links := maps.Clone(readset.links)
	digest, err := digestContext(ctx, a.folder, files, links, &a.hashes)
	if err != nil {
		return errors.New("project inputs could not be checked before saving the segment")
	}
	combined := record{files: files, skip: readset.skip, links: links, digest: digest}
	if !combined.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return fmt.Errorf("%w: project inputs changed before the segment could be saved", errProgressiveCacheSafety)
	}
	stat, err := os.Lstat(source)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() < 1 || stat.Size() > maxProgressiveSegmentBytes {
		return errors.New("rendered segment is empty or exceeds the 64 MiB storage limit")
	}
	oldFile := ""
	var old progressiveCacheSegment
	for i, entry := range manifest.Segments {
		mode := progressiveSegmentMode(j)
		if entry.From == j.From && entry.To == j.To && entry.Mode == mode {
			oldFile, old = entry.File, entry
			manifest.Segments = slices.Delete(manifest.Segments, i, i+1)
			break
		}
	}
	var total int64
	for _, entry := range manifest.Segments {
		total += entry.Size
	}
	if total+stat.Size() > progressiveCacheMaxBytes {
		return errProgressiveCacheFull
	}
	for _, entry := range manifest.Parked {
		total += entry.Size
	}
	for total+stat.Size() > progressiveCacheMaxBytes {
		total -= manifest.Parked[0].Size
		manifest.Parked = manifest.Parked[1:]
	}
	var disk unix.Statfs_t
	if err := unix.Statfs(source, &disk); err != nil {
		return err
	}
	if int64(disk.Bavail)*disk.Bsize < a.spareDisk {
		return errProgressiveCacheDisk
	}
	mode := progressiveSegmentMode(j)
	size, sha, err := a.linkSourceIntoProgressiveCache(ctx, source, mode, j.From, j.To)
	if err != nil {
		_ = a.removeProgressiveCacheOrphans(ctx, *manifest)
		return err
	}
	name := progressiveSegmentName(mode, j.From, j.To, sha)
	added := progressiveCacheSegment{From: j.From, To: j.To, Mode: mode, File: name, SHA256: sha, Size: size, Key: key}
	if key != "" {
		for _, earlier := range append([]progressiveCacheSegment{old}, manifest.Parked...) {
			if earlier.File == name {
				added.knownAs(earlier)
			}
		}
	}
	manifest.Segments = append(manifest.Segments, added)
	manifest.Parked = slices.DeleteFunc(manifest.Parked, func(p progressiveCacheSegment) bool { return p.File == name })
	if oldFile != "" && oldFile != name && old.Key != key {
		manifest.park(old)
	}
	slices.SortFunc(manifest.Segments, func(a, b progressiveCacheSegment) int {
		if a.From != b.From {
			return a.From - b.From
		}
		if a.To != b.To {
			return a.To - b.To
		}
		return strings.Compare(a.Mode, b.Mode)
	})
	manifest.Readset = cachedReadset(combined)
	if manifest.Inputs, err = a.progressiveCacheInputs(ctx, combined); err != nil {
		return errors.New("project inputs could not be checked before saving the segment")
	}
	if !combined.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return fmt.Errorf("%w: project inputs changed while the segment was saved", errProgressiveCacheSafety)
	}
	if !validProgressiveCacheManifest(*manifest) {
		return errors.New("saved Full preview manifest exceeded its safe limits")
	}
	if err := a.writeProgressiveCacheManifest(ctx, *manifest); err != nil {
		published, checkErr := a.progressiveSegmentPublished(ctx, settings, mode, j.From, j.To, name)
		if checkErr == nil && !published && oldFile != name {
			_ = a.removeProgressiveCacheFile(ctx, name)
		}
		return err
	}
	if oldFile != "" && oldFile != name {
		stillUsed := slices.ContainsFunc(manifest.files(), func(segment progressiveCacheSegment) bool {
			return segment.File == oldFile
		})
		if !stillUsed {
			_ = a.removeProgressiveCacheFile(ctx, oldFile)
		}
	}
	return nil
}

func (a *App) linkSourceIntoProgressiveCache(ctx context.Context, source, mode string, from, to int) (int64, string, error) {
	rel, err := filepath.Rel(a.folder, source)
	if err != nil || !filepath.IsAbs(source) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return 0, "", errors.New("rendered segment is outside the project folder")
	}
	sourceDir, err := openProjectDir(a.folder, filepath.Dir(rel), false)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = unix.Close(sourceDir) }()
	sourceFile, err := openAt(sourceDir, filepath.Base(rel), unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, "", err
	}
	info, err := sourceFile.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxProgressiveSegmentBytes {
		_ = sourceFile.Close()
		return 0, "", errors.New("rendered segment is empty or exceeds the 64 MiB storage limit")
	}
	digest, err := hashFileContext(ctx, sourceFile)
	_ = sourceFile.Close()
	if err != nil {
		return 0, "", err
	}
	cacheDir, err := openProjectDir(a.folder, progressiveCacheRoot, true)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = unix.Close(cacheDir) }()
	tmp := "segment-" + randCacheToken() + ".tmp"
	if err := unix.Linkat(sourceDir, filepath.Base(rel), cacheDir, tmp, 0); err != nil {
		return 0, "", err
	}
	defer func() { _ = unix.Unlinkat(cacheDir, tmp, 0) }()
	linked, err := openAt(cacheDir, tmp, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, "", err
	}
	linkedInfo, statErr := linked.Stat()
	linkedDigest, hashErr := hashFileContext(ctx, linked)
	_ = linked.Close()
	if statErr != nil || linkedInfo.Size() != info.Size() || hashErr != nil || linkedDigest != digest {
		return 0, "", errors.New("rendered segment changed while it was saved")
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	if err := unix.Renameat(cacheDir, tmp, cacheDir, progressiveSegmentName(mode, from, to, digest)); err != nil {
		return 0, "", err
	}
	if err := unix.Fsync(cacheDir); err != nil {
		return 0, "", err
	}
	return info.Size(), digest, nil
}

func (a *App) linkProgressiveSegment(ctx context.Context, name string, size int64, digest, jobDir string) error {
	cacheDir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(cacheDir) }()
	jobFD, err := openProjectDir(a.folder, jobDir, true)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(jobFD) }()
	if err := unix.Linkat(cacheDir, name, jobFD, "draft.mp4", 0); err != nil {
		return err
	}
	f, err := openAt(jobFD, "draft.mp4", unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		_ = unix.Unlinkat(jobFD, "draft.mp4", 0)
		return err
	}
	info, statErr := f.Stat()
	actual, hashErr := hashFileContext(ctx, f)
	_ = f.Close()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() != size || hashErr != nil || actual != digest {
		_ = unix.Unlinkat(jobFD, "draft.mp4", 0)
		return errors.New("saved preview segment changed while it was restored")
	}
	return nil
}

func (a *App) writeProgressiveCacheManifest(ctx context.Context, manifest progressiveCacheManifest) error {
	if !validProgressiveCacheManifest(manifest) {
		return errors.New("invalid saved preview manifest")
	}
	data, err := json.Marshal(manifest)
	if err != nil || len(data) > progressiveManifestMaxSize {
		return errors.New("saved preview manifest is too large")
	}
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, true)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	tmp := "manifest-" + randCacheToken() + ".tmp"
	f, err := createAt(dir, tmp)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = unix.Unlinkat(dir, tmp, 0) }()
	if _, err := io.Copy(f, contextReader{ctx: ctx, r: strings.NewReader(string(data))}); err != nil {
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
	if err := unix.Renameat(dir, tmp, dir, "manifest.json"); err != nil {
		return err
	}
	return unix.Fsync(dir)
}

func (a *App) clearProgressiveCache(ctx context.Context, manifest *progressiveCacheManifest) error {
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	if manifest != nil {
		for _, segment := range manifest.files() {
			if validProgressiveSegmentName(segment) {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := unix.Unlinkat(dir, segment.File, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
	}
	if err := unix.Unlinkat(dir, "manifest.json", 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return unix.Fsync(dir)
}

func (a *App) progressiveSegmentPublished(ctx context.Context, settings progressiveCacheSettings, mode string, from, to int,
	name string) (bool, error) {
	manifest, err := a.readProgressiveCacheManifest(ctx)
	if err != nil {
		return false, err
	}
	if manifest.Settings != settings || !manifest.Readset.record().stillContext(ctx, a.folder, &a.hashes) {
		return false, nil
	}
	for _, entry := range manifest.Segments {
		if entry.Mode == mode && entry.From == from && entry.To == to && entry.File == name {
			return true, nil
		}
	}
	return false, nil
}

func (a *App) removeProgressiveCacheFile(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !strings.HasPrefix(name, "segment-") || strings.ContainsAny(name, "/\\") || !strings.HasSuffix(name, ".mp4") {
		return errors.New("invalid saved segment path")
	}
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, false)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dir) }()
	if err := unix.Unlinkat(dir, name, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return unix.Fsync(dir)
}

func (a *App) removeProgressiveCacheOrphans(ctx context.Context, manifest progressiveCacheManifest) error {
	keep := make(map[string]bool, len(manifest.Segments))
	for _, segment := range manifest.files() {
		keep[segment.File] = true
	}
	dir, err := openProjectDir(a.folder, progressiveCacheRoot, true)
	if err != nil {
		return err
	}
	folder := os.NewFile(uintptr(dir), progressiveCacheRoot)
	if folder == nil {
		_ = unix.Close(dir)
		return errors.New("saved preview cache directory could not be read")
	}
	defer func() { _ = folder.Close() }()
	entries, err := folder.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		orphanedSegment := strings.HasPrefix(name, "segment-") &&
			(strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".mp4") && !keep[name])
		orphanedManifest := strings.HasPrefix(name, "manifest-") && strings.HasSuffix(name, ".tmp")
		if orphanedSegment || orphanedManifest {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := unix.Unlinkat(dir, name, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return unix.Fsync(dir)
}
