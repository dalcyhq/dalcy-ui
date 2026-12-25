// Package preflight finds the programs dalcy-ui needs at start-up and says which are missing.
package preflight

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Tools are the programs found. Agent is claude, or empty when it is not installed.
type Tools struct {
	Dalcy, FFmpeg, Bwrap, Agent string
}

// Find looks for dalcy, ffmpeg with ffprobe (DALCY_FFMPEG, else PATH), bwrap and claude. It returns a problem for
// each required program that is missing or, for bwrap, cannot create a sandbox, and a warning when claude is missing.
func Find(ctx context.Context) (Tools, []string, []string) {
	var t Tools
	var problems, warnings []string
	look := func(name, why string) string {
		p, err := exec.LookPath(name)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s is not on PATH; %s", name, why))
		}
		return p
	}
	t.Dalcy = look("dalcy", "install it with: go install github.com/dalcyhq/dalcy/cmd/dalcy@latest")
	if t.FFmpeg = os.Getenv("DALCY_FFMPEG"); t.FFmpeg == "" {
		t.FFmpeg = look("ffmpeg", "dalcy needs FFmpeg 9.1 or newer (or set DALCY_FFMPEG)")
	}
	if t.FFmpeg != "" {
		real, err := filepath.EvalSymlinks(t.FFmpeg)
		if err == nil {
			_, err = os.Stat(filepath.Join(filepath.Dir(real), "ffprobe"))
		}
		if err != nil {
			problems = append(problems, "ffprobe must sit beside the real ffmpeg program; the sandbox mounts only those "+
				"two and their libraries: "+err.Error())
		}
	}
	t.Bwrap = look("bwrap", "install bubblewrap (apt install bubblewrap); dalcy-ui runs every dalcy command in it")
	if t.Bwrap != "" {
		out, err := exec.CommandContext(ctx, t.Bwrap, "--unshare-all", "--ro-bind", "/usr", "/usr",
			"--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--", "/usr/bin/true").CombinedOutput()
		if err != nil {
			problems = append(problems, fmt.Sprintf("bwrap cannot create a sandbox here (user namespaces may be "+
				"turned off): %s", strings.TrimSpace(string(out))))
		}
	}
	if p, err := exec.LookPath("claude"); err == nil {
		t.Agent = p
	} else {
		warnings = append(warnings, "claude is not on PATH; the agent drawer stays off")
	}
	return t, problems, warnings
}
