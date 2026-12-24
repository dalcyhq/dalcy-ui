package media

import "regexp"

// dalcyTempName matches, relative to the folder, the temporary files dalcy writes. Each alternative is one of
// dalcy's own name forms, so that a file of the user is not taken for one.
var dalcyTempName = regexp.MustCompile(
	// In dalcy's working directory, which a plan has of its own: a probe cache entry being written, a part of a
	// render, a transcript or model digest being written, and the scratch directories.
	`^\.dalcy/(?:plans/[0-9a-f]{16}/)?(?:probe/[0-9a-f]{32}\.json\.tmp|chunks/[0-9a-f]{20}\.part\.[^/.]+|` +
		`(?:transcripts|models)/\.tmp-[0-9]+|(?:(?:loudness|scenes|silence|whisper|tighten)-[0-9]+|stab/run-[0-9]+)/.+)$` +
		// A plan being checked, and the work of a detection.
		`|^\.dalcy/plans/[0-9a-f]{16}\.tmp-[0-9]+/.+$` +
		`|^\.tmp/dalcy-detect-[0-9]+/.+$` +
		// Beside the file they become, wherever it is: a new project, an applied plan, an export, captions and a
		// joined render.
		`|(?:^|/)(?:\.init-[0-9]+\.yaml|\.dalcy-apply-[0-9]+|\.otio-[0-9]+|\.captions-[0-9a-f]{16}|` +
		`[^/]+\.part-[0-9a-f]{16}(?:\.[^/.]+)?)$`)

// dalcyTemp reports whether p, relative to the folder, is a temporary file of dalcy. It is never an input of a
// preview, though a run beside the preview, or a later one, can open one that is already there.
func dalcyTemp(p string) bool { return dalcyTempName.MatchString(p) }
