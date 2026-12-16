// Package sandbox runs dalcy commands inside bubblewrap, so that a command sees the opened folder, /usr, the dalcy and
// FFmpeg programs and a short list of /etc entries, and nothing else of the user's files.
package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Profile names what a sandboxed dalcy command may write.
type Profile int

const (
	// DalcyRead writes only .dalcy/ inside the folder: probe, check, edit plan, still, sheet, scope and drafts.
	DalcyRead Profile = iota + 1
	// DalcyInit writes in the folder, for `dalcy init` (New edit).
	DalcyInit
	// DalcyWrite writes in the folder, for `edit apply`.
	DalcyWrite
)

// etcEntries are the only /etc paths a dalcy command sees.
var etcEntries = []string{"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/fonts", "/etc/localtime"}

// Config names the programs the launcher uses.
type Config struct {
	Bwrap         string // the bubblewrap program
	Dalcy         string // the dalcy program
	FFmpeg        string // the ffmpeg program; ffprobe beside it is mounted too when it exists
	WhisperModels string // optional directory mounted read-only for transcription
}

// Launcher runs dalcy commands in a profile. It holds only resolved program paths and may be shared by goroutines.
type Launcher struct {
	bwrap, dalcy, ffmpeg, ffprobe, whisperModels string
	cacheID                                      string
}

// sandboxHome is HOME inside the sandbox: an empty read-only directory at a path of its own, so a folder anywhere on
// the host (the user's home included) keeps its own mount.
const sandboxHome = "/run/dalcy-ui-home"
const whisperModelsPath = "/run/dalcy-ui-models"

// ProjectFile is the default project filename used by dalcy.
const ProjectFile = "edit.dalcy.yaml"

// Result is what a finished command printed and its exit status. A non-zero exit is not an error: dalcy reports its
// diagnostics as JSON on stderr.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// New resolves the programs in cfg to their real paths.
func New(cfg Config) (*Launcher, error) {
	l := &Launcher{}
	for _, p := range []struct {
		dst  *string
		name string
	}{{&l.bwrap, cfg.Bwrap}, {&l.dalcy, cfg.Dalcy}, {&l.ffmpeg, cfg.FFmpeg}} {
		real, err := filepath.EvalSymlinks(p.name)
		if err != nil {
			return nil, fmt.Errorf("sandbox: %w", err)
		}
		*p.dst = real
	}
	if probe := filepath.Join(filepath.Dir(l.ffmpeg), "ffprobe"); fileExists(probe) {
		l.ffprobe = probe
	}
	if cfg.WhisperModels != "" {
		dir, err := openDir(cfg.WhisperModels)
		if err != nil {
			return nil, fmt.Errorf("whisper models: %w", err)
		}
		_ = dir.Close()
		l.whisperModels = cfg.WhisperModels
	}
	l.cacheID = commandIdentity(l.dalcy, l.ffmpeg, l.ffprobe)
	return l, nil
}

// CacheIdentity hashes the programs that produce draft previews. An empty value disables preview reuse when one
// of the program files cannot be verified.
func (l *Launcher) CacheIdentity() string { return l.cacheID }

func commandIdentity(paths ...string) string {
	h := sha256.New()
	for _, p := range paths {
		if p == "" {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return ""
		}
		if _, err := io.WriteString(h, p+"\x00"); err != nil {
			_ = f.Close()
			return ""
		}
		if _, err := io.Copy(h, f); err != nil {
			_ = f.Close()
			return ""
		}
		if err := f.Close(); err != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// WhisperModel returns the model visible inside the dalcy sandbox for a language.
func (l *Launcher) WhisperModel(language string) (string, error) {
	if l.whisperModels == "" {
		return "", nil
	}
	names := []string{"ggml-large-v3-turbo-q5_0.bin", "ggml-small.bin", "ggml-base.bin"}
	if language == "en" {
		names = []string{"ggml-base.en.bin"}
	}
	for _, name := range names {
		if st, err := os.Lstat(filepath.Join(l.whisperModels, name)); err == nil && st.Mode().IsRegular() {
			return filepath.Join(whisperModelsPath, name), nil
		}
	}
	return "", fmt.Errorf("no whisper model for language %q in %s", language, l.whisperModels)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Run checks the folder's mount sources and runs dalcy with args in profile, with the folder as working directory.
// It returns a *RefusedError, before any process starts, when the folder path holds a symlink, a "." or ".." part, or
// (for DalcyRead) a .dalcy that is a symlink, not a directory or owned by another user. It also returns one, after the
// sandbox started but before dalcy did, when a mount is not the folder or .dalcy it checked (see mountCheck).
// Cancelling ctx kills the sandbox's first process, which bubblewrap reports on its info pipe. Linux then kills every
// other process in the sandbox's process namespace before that process finishes exiting, and bubblewrap exits only
// after it, so Run returns only when no process of the run is left.
func (l *Launcher) Run(ctx context.Context, p Profile, folder string, args ...string) (Result, error) {
	return l.RunInto(ctx, p, folder, "", nil, args...)
}

// RunInto is Run with the open directory into, which the caller opened inside .dalcy, mounted at out (for DalcyRead):
// dalcy writes the files it would write in out, a fixed folder of .dalcy such as .dalcy/preview, in into instead, so
// each run can have a folder of its own. For out == ProjectFile, into is a project file mounted read-only,
// so check can resolve paths relative to the live folder. mountCheck compares what is mounted at out with into.
func (l *Launcher) RunInto(ctx context.Context, p Profile, folder, out string, into *os.File, args ...string) (Result,
	error) {
	root, err := openDir(folder)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = root.Close() }()
	files := []*os.File{root}
	points := []string{folder}
	mounts := []string{}
	switch p {
	case DalcyRead:
		work, err := openChild(root, ".dalcy", true, true)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = work.Close() }()
		files = append(files, work)
		points = append(points, filepath.Join(folder, ".dalcy"))
		mounts = append(mounts, "--ro-bind", fdPath(0), folder, "--bind", fdPath(1), filepath.Join(folder, ".dalcy"))
		if into != nil {
			files = append(files, into)
			points = append(points, filepath.Join(folder, out))
			kind := "--bind"
			if out == ProjectFile {
				kind = "--ro-bind"
			}
			mounts = append(mounts, kind, fdPath(2), filepath.Join(folder, out))
		}
	case DalcyInit, DalcyWrite:
		mounts = append(mounts, "--bind", fdPath(0), folder)
	default:
		return Result{}, errors.New("sandbox: unknown profile")
	}
	if l.whisperModels != "" {
		if err := Outside(l.whisperModels, []string{folder}); err != nil {
			return Result{}, err
		}
		models, err := openDir(l.whisperModels)
		if err != nil {
			return Result{}, err
		}
		defer func() { _ = models.Close() }()
		files = append(files, models)
		points = append(points, whisperModelsPath)
		mounts = append(mounts, "--ro-bind", fdPath(len(files)-1), whisperModelsPath)
	}
	checks, err := identities(files, points...)
	if err != nil {
		return Result{}, err
	}
	for _, prog := range []string{l.dalcy, l.ffmpeg, l.ffprobe} {
		if prog != "" {
			mounts = append([]string{"--ro-bind", prog, prog}, mounts...)
		}
	}
	env := [][2]string{{"HOME", sandboxHome}, {"PATH", filepath.Dir(l.ffmpeg) + ":/usr/bin"}, {"TMPDIR", "/tmp"},
		{"LANG", "C.UTF-8"}, {"XDG_CACHE_HOME", "/tmp/cache"}, {"DALCY_FFMPEG", l.ffmpeg}}
	info, infoW, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: %w", err)
	}
	defer func() { _ = info.Close() }()
	files = append(files, infoW)
	b := box{home: sandboxHome, mounts: mounts, env: env, checks: checks, info: 2 + len(files)}
	cmd := exec.CommandContext(ctx, l.bwrap, b.args(folder, append([]string{l.dalcy}, args...))...)
	cmd.Env = []string{}
	cmd.ExtraFiles = files
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	pid := make(chan int, 1)
	cmd.Cancel = func() error {
		if p := <-pid; p > 0 {
			return syscall.Kill(p, syscall.SIGKILL)
		}
		return cmd.Process.Kill() // bubblewrap ended before it started the sandbox
	}
	err = cmd.Start()
	_ = infoW.Close()
	if err == nil {
		go func() {
			var st struct {
				Pid int `json:"child-pid"`
			}
			_ = json.NewDecoder(info).Decode(&st) // ends at EOF when bubblewrap exits without writing
			pid <- st.Pid
		}()
		err = cmd.Wait()
	}
	res := Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		res.ExitCode = exit.ExitCode()
		return res, mountRefusal(res.ExitCode, res.Stderr)
	}
	if err != nil {
		return res, fmt.Errorf("sandbox: run dalcy: %w", err)
	}
	return res, nil
}

// refusedMount is the exit status mountCheck exits with, after it printed refusedPrefix and the mount point.
const refusedMount, refusedPrefix = 125, "dalcy-ui: refused mount "

// mountCheck runs first in every sandbox, as `sh -c`. Its arguments are pairs of a mount point and the device and
// inode dalcy-ui checked for the descriptor mounted there, then "--" and the command. bubblewrap mounts a descriptor
// by its path name, which can lead somewhere else by the time it mounts, so the script compares what is mounted and
// refuses to start the command when it differs. Mounts do not change after this point.
const mountCheck = `while [ "$1" != -- ]; do
  if [ "$(/usr/bin/stat -c %d:%i -- "$1" 2>/dev/null)" != "$2" ]; then
    printf '` + refusedPrefix + `%s\n' "$1" >&2; exit 125
  fi
  shift 2
done
shift; exec "$@"`

// identities pairs each mount point with the device and inode of the descriptor mounted there, for mountCheck.
func identities(files []*os.File, points ...string) ([]string, error) {
	var out []string
	for i, f := range files {
		var st unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &st); err != nil {
			return nil, refuse(points[i], err.Error())
		}
		out = append(out, points[i], fmt.Sprintf("%d:%d", st.Dev, st.Ino))
	}
	return out, nil
}

// mountRefusal returns the *RefusedError for a run that mountCheck stopped, an error for one that bubblewrap itself
// failed before the command started, or nil.
func mountRefusal(code int, stderr []byte) error {
	line, _, _ := strings.Cut(string(stderr), "\n")
	switch {
	case code == refusedMount && strings.HasPrefix(line, refusedPrefix):
		return refuse(strings.TrimPrefix(line, refusedPrefix), "what was mounted there is not what dalcy-ui checked")
	case strings.HasPrefix(line, "bwrap: "):
		return fmt.Errorf("sandbox: %s", line)
	}
	return nil
}

// CheckFolder makes the mount-source checks of a DalcyRead run without starting a process, creating .dalcy when it is
// missing. It returns the same *RefusedError Run would.
func CheckFolder(folder string) error {
	root, err := openDir(folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	work, err := openChild(root, ".dalcy", true, true)
	if err != nil {
		return err
	}
	return work.Close()
}

// fdPath names the i-th of cmd.ExtraFiles as bubblewrap sees it: extra files start at descriptor 3.
func fdPath(i int) string { return fmt.Sprintf("/proc/self/fd/%d", 3+i) }

// box is one sandbox: an empty read-only home, the /etc entries beyond the common ones, the mounts after /usr, /tmp
// and the home, the whole environment, and whether it shares the host network.
type box struct {
	home   string
	etc    []string
	mounts []string
	env    [][2]string
	net    bool
	checks []string // mount points and the identities mountCheck compares
	info   int      // the descriptor bubblewrap writes the sandbox's first process ID to, or 0
}

func (b box) args(folder string, cmd []string) []string {
	a := []string{"--die-with-parent", "--new-session", "--unshare-all", "--clearenv"}
	if b.net {
		a = append(a, "--share-net")
	}
	if b.info > 0 {
		a = append(a, "--info-fd", strconv.Itoa(b.info))
	}
	a = append(a, "--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64", "--symlink", "usr/sbin", "/sbin",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", b.home)
	for _, e := range slices.Concat(etcEntries, b.etc) {
		a = append(a, "--ro-bind-try", e, e)
	}
	a = append(a, b.mounts...)
	for _, kv := range b.env {
		a = append(a, "--setenv", kv[0], kv[1])
	}
	// The sandbox's own root and home become read-only; /tmp and the mounts keep their modes.
	a = append(a, "--remount-ro", b.home, "--remount-ro", "/", "--chdir", folder, "--")
	if len(b.checks) > 0 {
		a = append(append(append(a, "/usr/bin/sh", "-c", mountCheck, "sh"), b.checks...), "--")
	}
	return append(a, cmd...)
}
