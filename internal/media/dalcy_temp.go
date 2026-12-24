package media

import (
	"context"
	"os"
	"path/filepath"
	"regexp"

	"go.yaml.in/yaml/v3"
)

// dalcyTempName matches, relative to the folder, the locks and temporary files dalcy writes: each alternative is a
// folder dalcy writes in with the names it gives there.
var dalcyTempName = regexp.MustCompile(
	// In the project's working directory only: the lock of an apply, the scratch of a stabilize analysis, and a plan
	// being checked.
	`^\.dalcy/(?:apply\.lock|stab/run-[0-9]+/(?:graph\.txt|ffmpeg\.log|motion\.trf)|` +
		`plans/[0-9a-f]{16}\.tmp-[0-9]+/(?:edit\.dalcy\.yaml|plan\.json))$` +
		// In the working directory, which a plan has of its own: the lock and the parts of a chunked render, a probe
		// cache entry, a transcript or a model digest being written, and the scratch directories.
		`|^\.dalcy/(?:plans/[0-9a-f]{16}/)?(?:chunks\.lock|chunks/[0-9a-f]{20}\.part\.[^/.]+|` +
		`probe/[0-9a-f]{32}\.json\.tmp|(?:transcripts|models)/\.tmp-[0-9]+|loudness-[0-9]+/(?:graph\.txt|ffmpeg\.log)|` +
		`(?:scenes|silence)-[0-9]+/ffmpeg\.log|whisper-[0-9]+/(?:words\.jsonl|ffmpeg\.log)|` +
		`tighten-[0-9]+/(?:sound\.wav|ffmpeg\.log))$` +
		// The work of a detection.
		`|^\.tmp/dalcy-detect-[0-9]+/(?:frame-[0-9]{3,}\.jpg|ffmpeg-[0-9]{3,}\.log|matte-sendcmd-[0-9]+\.txt|` +
		`matte-output\.mkv|matte-ffmpeg\.log)$` +
		// Beside the project: a new project and an applied plan.
		`|^(?:\.init-[0-9]+\.yaml|\.dalcy-apply-[0-9]+)$` +
		// Beside an output, which the command line can put in any folder: an export, captions and a joined render.
		`|(?:^|/)(?:\.otio-[0-9]+|\.captions-[0-9a-f]{16}|[^/]+\.part-[0-9a-f]{16}(?:\.[^/.]+)?)$`)

// dalcyTemp reports whether p, relative to the folder, has the place and name of a lock or temporary file of dalcy.
// A run beside the preview, or a later one, can open one that is already there. A file of the user can have such a
// name too, so the recorder first asks whether the project names p.
func dalcyTemp(p string) bool { return dalcyTempName.MatchString(p) }

// projectInputs returns the files of the folder that the project file name can make dalcy read, relative to the
// folder: every text of the project taken as a path, as written and with its links resolved. So it needs no list of
// the fields that name files. It returns nil when the project cannot be read: then nothing is known to be no input.
func (a *App) projectInputs(ctx context.Context, name string) map[string]bool {
	var data []byte
	err := a.inRoot(func(r *os.Root) (err error) {
		data, _, err = readRegular(ctx, r, name, 0)
		return err
	})
	var doc yaml.Node
	if err != nil || yaml.Unmarshal(data, &doc) != nil {
		return nil
	}
	real, err := filepath.EvalSymlinks(a.folder)
	if err != nil {
		return nil
	}
	inputs := map[string]bool{}
	add := func(folder, p string) {
		if rel, err := filepath.Rel(folder, p); err == nil && filepath.IsLocal(rel) {
			inputs[rel] = true
		}
	}
	seen := map[string]bool{}
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		for _, c := range n.Content {
			walk(c)
		}
		if n.Kind != yaml.ScalarNode || n.Value == "" || seen[n.Value] {
			return
		}
		seen[n.Value] = true
		p := n.Value
		if !filepath.IsAbs(p) {
			p = filepath.Join(a.folder, p)
		}
		add(a.folder, filepath.Clean(p))
		if file, err := filepath.EvalSymlinks(p); err == nil {
			add(real, file)
		}
	}
	walk(&doc)
	return inputs
}
