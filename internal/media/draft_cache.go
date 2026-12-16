package media

import (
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

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

const draftCacheVersion = 1
const draftCacheRoot = ".dalcy/ui/draft-cache"
const draftCacheManifestLimit = 2 << 20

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
		FPS: j.fps, Args: slices.Clone(args), Runner: identity.CacheIdentity()}, true
}

func (a *App) loadDraftCache(s *server.Session, j *Job, args []string) (string, bool) {
	settings, ok := a.draftSettings(j, args)
	if !ok || settings.FPS < 0 || !a.holds(settings.Revision) {
		return "", false
	}
	var manifest draftCacheManifest
	if err := a.inRoot(func(root *os.Root) error {
		f, err := root.Open(filepath.Join(draftCacheRoot, "manifest.json"))
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > draftCacheManifestLimit {
			return errors.New("invalid draft cache manifest")
		}
		data, err := io.ReadAll(io.LimitReader(f, draftCacheManifestLimit+1))
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &manifest)
	}); err != nil {
		return "", false
	}
	if manifest.Settings.Version != settings.Version || manifest.Settings.Revision != settings.Revision ||
		manifest.Settings.Frames != settings.Frames || manifest.Settings.FPS != settings.FPS ||
		manifest.Settings.Runner != settings.Runner || !slices.Equal(manifest.Settings.Args, settings.Args) ||
		manifest.Size < 1 || manifest.Artifact != "draft.mp4" ||
		len(manifest.SHA256) != sha256.Size*2 || !manifest.Readset.record().still(a.folder, &a.hashes) ||
		!a.holds(settings.Revision) {
		return "", false
	}
	var digest string
	const cachedArtifact = draftCacheRoot + "/draft.mp4"
	jobArtifact := filepath.Join(j.dir, "draft.mp4")
	tmp := filepath.Join(j.dir, "draft-"+randCacheToken()+".tmp")
	if err := a.inRoot(func(root *os.Root) error {
		if err := root.MkdirAll(j.dir, 0o700); err != nil {
			return err
		}
		f, err := root.Open(cachedArtifact)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() != manifest.Size {
			return errors.New("invalid cached draft artifact")
		}
		out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer func() { _ = out.Close(); _ = root.Remove(tmp) }()
		h := sha256.New()
		copied, err := io.Copy(io.MultiWriter(out, h), f)
		if err != nil {
			return err
		}
		digest = hex.EncodeToString(h.Sum(nil))
		if copied != manifest.Size {
			return errors.New("cached draft changed while it was copied")
		}
		if err := out.Sync(); err != nil {
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		if err := root.Rename(tmp, jobArtifact); err != nil {
			return err
		}
		return nil
	}); err != nil || digest != manifest.SHA256 || !a.holds(settings.Revision) {
		return "", false
	}
	if !manifest.Readset.record().still(a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return "", false
	}
	url, err := s.Register(jobArtifact)
	if err != nil {
		return "", false
	}
	return url, true
}

func (a *App) saveDraftCache(j *Job, args []string, rec record, source string) error {
	settings, ok := a.draftSettings(j, args)
	if !ok || settings.FPS < 0 || !rec.still(a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return errors.New("draft inputs could not be verified for caching")
	}
	rel, err := filepath.Rel(a.folder, source)
	if err != nil || !filepath.IsAbs(source) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("draft artifact is outside the project folder")
	}
	if err := a.inRoot(func(root *os.Root) error {
		if err := root.MkdirAll(draftCacheRoot, 0o700); err != nil {
			return err
		}
		input, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = input.Close() }()
		st, err := input.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() < 1 {
			return errors.New("dalcy's draft is not a regular non-empty file")
		}
		tmp := filepath.Join(draftCacheRoot, "draft-"+randCacheToken()+".tmp")
		out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer func() { _ = out.Close(); _ = root.Remove(tmp) }()
		h := sha256.New()
		copied, err := io.Copy(io.MultiWriter(out, h), input)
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
		if err := root.Rename(tmp, filepath.Join(draftCacheRoot, "draft.mp4")); err != nil {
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
		manifestTmp := filepath.Join(draftCacheRoot, "manifest-"+randCacheToken()+".tmp")
		f, err := root.OpenFile(manifestTmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = root.Remove(manifestTmp)
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = root.Remove(manifestTmp)
			return err
		}
		if err := f.Close(); err != nil {
			_ = root.Remove(manifestTmp)
			return err
		}
		if err := root.Rename(manifestTmp, filepath.Join(draftCacheRoot, "manifest.json")); err != nil {
			_ = root.Remove(manifestTmp)
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	if !rec.still(a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return errors.New("project inputs changed while caching the draft")
	}
	return nil
}

func randCacheToken() string { return rand.Text() }
