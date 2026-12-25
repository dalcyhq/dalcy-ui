package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// libraries are the shared libraries of FFmpeg that lie outside /usr, as an FFmpeg from conda-forge has them.
type libraries struct {
	mounts  []string // the bubblewrap arguments that mount them
	files   []string // their paths, in order
	missing []string // the names or paths that no file was found for
}

// linkedLibraries asks ldd which libraries the programs load, in the environment of the sandbox, so without
// LD_LIBRARY_PATH. A program that is static, or that ldd cannot read, adds none; CheckFFmpeg then says whether it runs.
func linkedLibraries(programs ...string) libraries {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var l libraries
	var dirs []string
	seen := map[string]string{}
	for _, program := range programs {
		if program == "" {
			continue
		}
		cmd := exec.CommandContext(ctx, "/usr/bin/ldd", program)
		cmd.Env = []string{"LC_ALL=C"}
		out, _ := cmd.Output()
		for _, line := range strings.Split(string(out), "\n") {
			if i := strings.LastIndex(line, " (0x"); i >= 0 {
				line = line[:i]
			}
			// A name before "=>" is a path when the program names a file: its own loader, which ldd replaces with the
			// system's, or a library linked by its path. The program asks for that path.
			name, file, _ := strings.Cut(strings.TrimSpace(line), " => ")
			if file == "not found" {
				l.missing = append(l.missing, name)
				continue
			}
			for _, path := range []string{name, file} {
				// The path can hold "..", as in bin/../lib/libz.so.1. The sandbox has no symlink on the way to it, so
				// there the clean path is the same file, once each directory before a ".." exists.
				clean := filepath.Clean(path)
				if !filepath.IsAbs(path) || inSystem(clean) {
					continue
				}
				if !fileExists(path) {
					l.missing = append(l.missing, path) // ldd does not look for the program's own loader
					continue
				}
				for i := range path {
					if strings.HasPrefix(path[i:], "/../") {
						dirs = append(dirs, filepath.Clean(path[:i]))
					}
				}
				seen[clean] = path
			}
		}
	}
	slices.Sort(l.missing)
	l.missing = slices.Compact(l.missing)
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
		if !inSystem(dir) {
			l.mounts = append(l.mounts, "--dir", dir)
		}
	}
	for clean := range seen {
		l.files = append(l.files, clean)
	}
	slices.Sort(l.files)
	for _, clean := range l.files {
		l.mounts = append(l.mounts, "--ro-bind", seen[clean], clean) // bubblewrap follows symlinks to the file
	}
	return l
}

// inSystem reports whether every sandbox has path already.
func inSystem(path string) bool {
	return slices.ContainsFunc([]string{"/usr/", "/lib/", "/lib64/"}, func(dir string) bool {
		return strings.HasPrefix(path+"/", dir)
	})
}

// programMounts mounts dalcy, FFmpeg and FFmpeg's libraries at their own paths, read-only.
func (l *Launcher) programMounts() []string {
	mounts := slices.Clone(l.libraries.mounts)
	for _, prog := range []string{l.ffprobe, l.ffmpeg, l.dalcy} {
		if prog != "" {
			mounts = append(mounts, "--ro-bind", prog, prog)
		}
	}
	return mounts
}

// CheckFFmpeg runs ffmpeg and ffprobe once in a sandbox, as dalcy will, and says what stops them.
func (l *Launcher) CheckFFmpeg(ctx context.Context) error {
	b := box{home: sandboxHome, mounts: l.programMounts(), env: l.baseEnv()}
	for _, prog := range []string{l.ffmpeg, l.ffprobe} {
		if prog == "" {
			continue
		}
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, l.bwrap, b.args("/", []string{prog, "-version"})...)
		cmd.Env, cmd.Stderr = []string{}, &stderr
		err := cmd.Run()
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := strings.TrimSpace(stderr.String())
		if reason == "" {
			reason = err.Error()
		}
		if len(l.libraries.missing) > 0 {
			reason += "; libraries not found: " + strings.Join(l.libraries.missing, ", ")
		}
		return fmt.Errorf("%s does not run in the sandbox: %w", prog, errors.New(reason))
	}
	return nil
}
