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
	Bwrap           string // the bubblewrap program
	Dalcy           string // the dalcy program
	FFmpeg          string // the ffmpeg program; ffprobe beside it is mounted too when it exists
	WhisperModels   string // optional directory mounted read-only for transcription
	DetectorModel   string // optional OpenVINO IR XML model with a sibling .bin weights file
	DetectorFormat  string // coco6 or ssd7, as accepted by dalcy detect
	DetectorClasses string // default detection classes, as name:id pairs
	DetectorRuntime string // optional Python environment directory with OpenVINO, OpenCV and NumPy
	PersonModel     string // optional model dedicated to person detections
	PersonFormat    string // coco6 or ssd7 for the person model
	PersonClasses   string // person model labels and IDs, normally person:0
	FaceModel       string // optional model dedicated to face detections
	FaceFormat      string // coco6 or ssd7 for the face model
	FaceClasses     string // face model labels and IDs, normally face:0
}

type detectorModel struct {
	name, path, format, classes string
}

// Launcher runs dalcy commands in a profile. It holds only resolved program paths and may be shared by goroutines.
type Launcher struct {
	bwrap, dalcy, ffmpeg, ffprobe, whisperModels string
	detectors                                    []detectorModel
	detectorClasses                              string
	detectorRuntime                              string
	cacheID                                      string
	libraries                                    libraries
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
	if cfg.DetectorRuntime != "" && cfg.DetectorModel == "" && cfg.PersonModel == "" && cfg.FaceModel == "" {
		return nil, errors.New("detector runtime requires a detector model")
	}
	for _, item := range []struct {
		name, path, format, classes string
	}{{"generic", cfg.DetectorModel, cfg.DetectorFormat, cfg.DetectorClasses},
		{"person", cfg.PersonModel, cfg.PersonFormat, cfg.PersonClasses}, {"face", cfg.FaceModel, cfg.FaceFormat, cfg.FaceClasses}} {
		if item.path == "" {
			continue
		}
		if item.format == "" {
			item.format = "coco6"
		}
		if item.format != "coco6" && item.format != "ssd7" {
			return nil, fmt.Errorf("%s detector format must be coco6 or ssd7", item.name)
		}
		if item.classes == "" {
			switch item.name {
			case "person":
				item.classes = "person:0"
			case "face":
				item.classes = "face:0"
			default:
				item.classes = "person:0"
			}
		}
		if err := validateDetectorClasses(item.classes); err != nil {
			return nil, err
		}
		model, err := filepath.EvalSymlinks(item.path)
		if err != nil {
			return nil, fmt.Errorf("%s detector model: %w", item.name, err)
		}
		if filepath.Ext(model) != ".xml" {
			return nil, fmt.Errorf("%s detector model must be an OpenVINO .xml file with a sibling .bin file", item.name)
		}
		dir, err := openDir(filepath.Dir(model))
		if err != nil {
			return nil, fmt.Errorf("%s detector model: %w", item.name, err)
		}
		xml, xmlErr := openModelFile(dir, filepath.Base(model))
		bin, binErr := openModelFile(dir, strings.TrimSuffix(filepath.Base(model), ".xml")+".bin")
		_ = dir.Close()
		if xml != nil {
			_ = xml.Close()
		}
		if bin != nil {
			_ = bin.Close()
		}
		if xmlErr != nil {
			return nil, fmt.Errorf("%s detector model XML: %w", item.name, xmlErr)
		}
		if binErr != nil {
			return nil, fmt.Errorf("%s detector model weights: %w", item.name, binErr)
		}
		l.detectors = append(l.detectors, detectorModel{item.name, model, item.format, item.classes})
	}
	if len(l.detectors) > 0 {
		l.detectorClasses = detectorClassSummary(l.detectors)
		if cfg.DetectorRuntime != "" {
			runtime, err := filepath.Abs(cfg.DetectorRuntime)
			if err != nil {
				return nil, fmt.Errorf("detector runtime: %w", err)
			}
			root, err := openDir(runtime)
			if err != nil {
				return nil, fmt.Errorf("detector runtime: %w", err)
			}
			_ = root.Close()
			if _, err := os.Stat(filepath.Join(runtime, "bin", "python3")); err != nil {
				return nil, fmt.Errorf("detector runtime must contain bin/python3: %w", err)
			}
			l.detectorRuntime = runtime
		}
	}
	l.libraries = linkedLibraries(l.ffmpeg, l.ffprobe)
	l.cacheID = commandIdentity(append([]string{l.dalcy, l.ffmpeg, l.ffprobe}, l.libraries.files...)...)
	return l, nil
}

// DetectorClasses returns the configured detector labels and IDs, or the default when a detector is enabled.
func (l *Launcher) DetectorClasses() string { return l.detectorClasses }

// DetectorConfigured reports whether the launcher has a local object detector.
func (l *Launcher) DetectorConfigured() bool { return len(l.detectors) > 0 }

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
// so check can resolve paths relative to the live folder. For out == ".", into is the folder itself, opened by the
// caller: it is mounted at folder in place of the directory that path leads to now. mountCheck compares what is mounted
// at out with into.
func (l *Launcher) RunInto(ctx context.Context, p Profile, folder, out string, into *os.File, args ...string) (Result,
	error) {
	return l.runInto(ctx, p, folder, out, into, "", nil, false, args...)
}

// RunSpare is RunInto at the lowest processor priority, so that the command takes only what other programs leave.
func (l *Launcher) RunSpare(ctx context.Context, p Profile, folder, out string, into *os.File, args ...string) (Result,
	error) {
	return l.runInto(ctx, p, folder, out, into, "", nil, true, args...)
}

// RunDetect runs a bounded detector command with only the configured model files mounted read-only. It gives the
// command a private writable working directory under .dalcy/ui, where dalcy keeps and removes sampled frames.
func (l *Launcher) RunDetect(ctx context.Context, folder string, args ...string) (Result, error) {
	if len(l.detectors) == 0 {
		return Result{}, errors.New("object detection is not configured; set --detect-model, --detect-person-model or --detect-face-model")
	}
	classArg := l.defaultDetectorClasses()
	filteredArgs := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		if i+1 < len(args) && args[i] == "--classes" {
			classArg = args[i+1]
			i += 2
			continue
		}
		filteredArgs = append(filteredArgs, args[i])
		i++
	}
	if err := validateDetectorClasses(classArg); err != nil {
		return Result{}, err
	}
	model, classArg, err := l.detectorForClasses(classArg)
	if err != nil {
		return Result{}, err
	}
	return l.runInto(ctx, DalcyRead, folder, "", nil, "ui", &model, false,
		append([]string{"detect", "--model", detectorModelPath(model.name), "--format", model.format,
			"--classes", classArg}, filteredArgs...)...)
}

func (l *Launcher) defaultDetectorClasses() string {
	for _, preferred := range []string{"person", "generic", "face"} {
		for _, model := range l.detectors {
			if model.name == preferred {
				return model.classes
			}
		}
	}
	return ""
}

// DetectorClassError says that no configured model can look for the requested classes. No detection ran.
type DetectorClassError struct{ Reason string }

func (e *DetectorClassError) Error() string {
	return e.Reason + ". No detection ran, so do not treat the video as checked."
}

// detectorForClasses picks the model for the requested classes by their names, and gives them back with the class IDs of
// that model, because the same class can have another ID in another model. A person or a face is looked for only with the
// model configured for it, when there is one.
func (l *Launcher) detectorForClasses(classes string) (detectorModel, string, error) {
	wanted := classNames(classes)
	refuse := func(format string, args ...any) (detectorModel, string, error) {
		return detectorModel{}, "", &DetectorClassError{Reason: fmt.Sprintf(format, args...)}
	}
	dedicated := func(name string) int {
		return slices.IndexFunc(l.detectors, func(m detectorModel) bool { return m.name == name })
	}
	if slices.Contains(wanted, "person") && slices.Contains(wanted, "face") && dedicated("person") >= 0 && dedicated("face") >= 0 {
		return refuse("person and face each have a model of their own. Ask for person and for face in separate detections")
	}
	for _, name := range []string{"person", "face"} {
		i := dedicated(name)
		if i < 0 || !slices.Contains(wanted, name) {
			continue
		}
		model := l.detectors[i]
		if _, ok := model.classIDs([]string{name}); !ok {
			return refuse("the %[1]s model has no class named %[1]s; it has %[2]s. Start dalcy-ui with "+
				"--detect-%[1]s-classes %[1]s:<id>", name, model.classes)
		}
		args, ok := model.classIDs(wanted)
		if !ok {
			return refuse("the %[1]s model finds only %[2]s. Ask for %[1]s in a detection of its own", name, model.classes)
		}
		return model, args, nil
	}
	for _, name := range []string{"generic", "person", "face"} {
		for _, model := range l.detectors {
			if args, ok := model.classIDs(wanted); ok && model.name == name {
				return model, args, nil
			}
		}
	}
	return refuse("no configured detector model finds %s; configured: %s", strings.Join(wanted, " and "),
		detectorClassSummary(l.detectors))
}

// classIDs gives the named classes as name:id pairs with the model's IDs, or false when the model lacks one.
func (m detectorModel) classIDs(names []string) (string, bool) {
	var pairs []string
	for _, name := range names {
		for _, item := range strings.Split(m.classes, ",") {
			if have, id, _ := strings.Cut(strings.TrimSpace(item), ":"); strings.TrimSpace(have) == name {
				pairs = append(pairs, name+":"+strings.TrimSpace(id))
			}
		}
	}
	return strings.Join(pairs, ","), len(names) > 0 && len(pairs) == len(names)
}

func classNames(classes string) []string {
	var names []string
	for _, item := range strings.Split(classes, ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(item), ":")
		names = append(names, strings.TrimSpace(name))
	}
	return names
}

func detectorClassSummary(models []detectorModel) string {
	var items []string
	for _, model := range models {
		items = append(items, model.name+" model: "+model.classes)
	}
	return strings.Join(items, "; ")
}

func validateDetectorClasses(value string) error {
	if len(value) > 2048 {
		return errors.New("detector classes must be at most 2048 bytes")
	}
	seenNames, seenIDs := map[string]bool{}, map[int]bool{}
	items := strings.Split(value, ",")
	if len(items) == 0 || len(items) > 80 {
		return errors.New("detector classes must name between 1 and 80 classes")
	}
	for _, item := range items {
		name, idText, ok := strings.Cut(strings.TrimSpace(item), ":")
		if !ok || strings.TrimSpace(name) == "" || len(name) > 80 {
			return errors.New("detector classes must use name:id pairs")
		}
		id, err := strconv.Atoi(strings.TrimSpace(idText))
		if err != nil || id < 0 || id > 1_000_000 {
			return errors.New("detector class ids must be integers from 0 to 1000000")
		}
		name = strings.TrimSpace(name)
		if seenNames[name] || seenIDs[id] {
			return errors.New("detector class names and ids must be unique")
		}
		seenNames[name], seenIDs[id] = true, true
	}
	return nil
}

func detectorModelPath(name string) string {
	if name == "generic" {
		return "/run/dalcy-ui-detector/model.xml"
	}
	return "/run/dalcy-ui-detector/" + name + "/model.xml"
}

const detectorRuntimePath = "/run/dalcy-ui-runtime"

func (l *Launcher) runInto(ctx context.Context, p Profile, folder, out string, into *os.File, chdir string,
	detector *detectorModel, spare bool, args ...string) (Result, error) {
	var root *os.File
	if out == "." && into != nil {
		if p != DalcyRead {
			return Result{}, errors.New("sandbox: an opened folder requires the read profile")
		}
		root, into = into, nil
	} else {
		var err error
		if root, err = openDir(folder); err != nil {
			return Result{}, err
		}
		defer func() { _ = root.Close() }()
	}
	files := []*os.File{root}
	points := []string{folder}
	var owned []*os.File
	defer func() {
		for _, f := range owned {
			_ = f.Close()
		}
	}()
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
		if chdir == "ui" {
			ui, err := openChild(work, "ui", true, true)
			if err != nil {
				return Result{}, err
			}
			files = append(files, ui)
			owned = append(owned, ui)
			points = append(points, filepath.Join(folder, ".dalcy", "ui"))
		} else if chdir != "" {
			return Result{}, errors.New("sandbox: unsupported working directory")
		}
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
		if chdir != "" || detector != nil {
			return Result{}, errors.New("sandbox: detector requires the read profile")
		}
		mounts = append(mounts, "--bind", fdPath(0), folder)
	default:
		return Result{}, errors.New("sandbox: unknown profile")
	}
	if detector != nil {
		if l.detectorRuntime != "" {
			if err := Outside(l.detectorRuntime, []string{folder}); err != nil {
				return Result{}, err
			}
			runtime, err := openDir(l.detectorRuntime)
			if err != nil {
				return Result{}, err
			}
			files = append(files, runtime)
			owned = append(owned, runtime)
			points = append(points, detectorRuntimePath)
			mounts = append(mounts, "--dir", detectorRuntimePath, "--ro-bind", fdPath(len(files)-1), detectorRuntimePath)
		}
		if err := Outside(detector.path, []string{folder}); err != nil {
			return Result{}, err
		}
		dir, err := openDir(filepath.Dir(detector.path))
		if err != nil {
			return Result{}, err
		}
		xml, err := openModelFile(dir, filepath.Base(detector.path))
		if err != nil {
			_ = dir.Close()
			return Result{}, err
		}
		binName := strings.TrimSuffix(filepath.Base(detector.path), ".xml") + ".bin"
		bin, err := openModelFile(dir, binName)
		_ = dir.Close()
		if err != nil {
			_ = xml.Close()
			return Result{}, err
		}
		files = append(files, xml, bin)
		owned = append(owned, xml, bin)
		xmlPath := detectorModelPath(detector.name)
		binPath := strings.TrimSuffix(xmlPath, ".xml") + ".bin"
		points = append(points, xmlPath, binPath)
		mounts = append(mounts, "--dir", filepath.Dir(xmlPath), "--ro-bind", fdPath(len(files)-2), xmlPath,
			"--ro-bind", fdPath(len(files)-1), binPath)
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
	mounts = append(l.programMounts(), mounts...)
	env := l.baseEnv()
	if detector != nil && l.detectorRuntime != "" {
		env = append(env, [2]string{"DALCY_OPENVINO_PYTHON", filepath.Join(detectorRuntimePath, "bin", "python3")})
	}
	info, infoW, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("sandbox: %w", err)
	}
	defer func() { _ = info.Close() }()
	files = append(files, infoW)
	cwd := folder
	if chdir == "ui" {
		cwd = filepath.Join(folder, ".dalcy", "ui")
	}
	b := box{home: sandboxHome, mounts: mounts, env: env, checks: checks, info: 2 + len(files)}
	dalcy := []string{l.dalcy}
	if spare {
		dalcy = []string{"/usr/bin/sh", "-c", lowPriority, "sh", l.dalcy}
	}
	cmd := exec.CommandContext(ctx, l.bwrap, b.args(cwd, append(dalcy, args...))...)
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

// baseEnv is the environment of every dalcy command.
func (l *Launcher) baseEnv() [][2]string {
	return [][2]string{{"HOME", sandboxHome}, {"PATH", filepath.Dir(l.ffmpeg) + ":/usr/bin"}, {"TMPDIR", "/tmp"},
		{"LANG", "C.UTF-8"}, {"XDG_CACHE_HOME", "/tmp/cache"}, {"DALCY_FFMPEG", l.ffmpeg}}
}

// lowPriority runs its arguments at the lowest priority, as `sh -c`. bubblewrap starts a new session, and a kernel that
// groups processes by session compares the groups' priorities, so the script lowers the group's too where there is one.
const lowPriority = `[ ! -w /proc/self/autogroup ] || { echo 19 >/proc/self/autogroup; } 2>/dev/null || :
exec /usr/bin/nice -n 19 "$@"`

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
