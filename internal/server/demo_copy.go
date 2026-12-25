package server

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
	"golang.org/x/sys/unix"
)

func demoWrite(path string) bool {
	switch path {
	case "/api/page", "/api/selection", "/api/view", "/api/session/end", "/api/youtube/signin", "/api/youtube/upload",
		"/api/chat/new", "/api/chat/restart", "/api/chat/answer":
		return false
	default:
		return true
	}
}

func (in *instance) serveCopyDemo(w http.ResponseWriter) {
	if !in.demo || in.active != in.startup {
		http.Error(w, "The active project is not the demo.", http.StatusConflict)
		return
	}
	state, err := in.listProjects()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	stage := filepath.Join(in.projectsRoot, ".demo-copy-"+randHex(16))
	if err := os.Mkdir(stage, 0700); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := copyDemo(filepath.Join(in.projectsRoot, in.startup), stage); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	stageRoot, err := os.OpenRoot(stage)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = stageRoot.Close() }()
	var id, name, folder string
	for n := 1; ; n++ {
		id, name = "demo-copy", "Demo copy"
		if n > 1 {
			id, name = fmt.Sprintf("demo-copy-%d", n), fmt.Sprintf("Demo copy %d", n)
		}
		used := false
		for _, project := range state.Projects {
			used = used || strings.EqualFold(project.Name, name)
		}
		if used {
			continue
		}
		if err := writeProjectName(stageRoot, name); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := initProjectID(stageRoot); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		folder = filepath.Join(in.projectsRoot, id)
		err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, folder, unix.RENAME_NOREPLACE)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		break
	}
	root, err := in.openProject(id)
	if err != nil {
		_ = os.Rename(folder, stage)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	app, err := in.build(folder)
	if err != nil {
		_ = root.Close()
		_ = os.Rename(folder, stage)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	in.activate(root, app, id, false)
	w.Header().Set("X-Dalcy-Project", in.version)
	in.publishProjects()
	w.WriteHeader(http.StatusNoContent)
}

// copyDemo copies project files without copying preview caches. The mattes that the project uses and the applied-edit
// history are preserved separately because they belong to the project.
func copyDemo(source, destination string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	remaining := int64(1 << 30)
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == ".dalcy" {
			return filepath.SkipDir
		}
		if rel == "." {
			return nil
		}
		if entry.IsDir() {
			return os.Mkdir(filepath.Join(destination, rel), 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("cannot copy demo file %q: not a regular file", rel)
		}
		return copyDemoFile(root, rel, filepath.Join(destination, rel), &remaining)
	})
	if err != nil {
		return err
	}
	if err := copyDemoMattes(root, destination, &remaining); err != nil {
		return err
	}
	const history = ".dalcy/ui/applied-edits.json"
	info, err := root.Lstat(history)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("demo edit history is not a regular file")
	}
	if err := os.MkdirAll(filepath.Join(destination, ".dalcy/ui"), 0700); err != nil {
		return err
	}
	return copyDemoFile(root, history, filepath.Join(destination, history), &remaining)
}

// demoProjectLimit bounds the project file that is searched for mattes. The media app reads no larger one.
const demoProjectLimit = 16 << 20

// copyDemoMattes copies the mattes under .dalcy that the copied project names, because dalcy refuses a project without
// them. It reads the copy, as the demo's own file can change meanwhile. A matte that the demo lacks too is left out;
// dalcy's check of the copy then names it.
func copyDemoMattes(root *os.Root, destination string, remaining *int64) error {
	copied, err := os.Open(filepath.Join(destination, "edit.dalcy.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = copied.Close() }()
	project, err := io.ReadAll(io.LimitReader(copied, demoProjectLimit+1))
	if err != nil {
		return err
	}
	if len(project) > demoProjectLimit {
		return fmt.Errorf("edit.dalcy.yaml is larger than %d MiB", demoProjectLimit>>20)
	}
	var doc any
	if yaml.Unmarshal(project, &doc) != nil {
		return nil // the page shows what dalcy says of the file
	}
	files := map[string]bool{}
	matteFiles(doc, files)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.MkdirAll(filepath.Join(destination, filepath.Dir(name)), 0700); err != nil {
			return err
		}
		if err := copyDemoFile(root, name, filepath.Join(destination, name), remaining); err != nil {
			return fmt.Errorf("copy the matte %s: %w", name, err)
		}
	}
	return nil
}

// matteFiles collects the files under .dalcy that the mattes in v name.
func matteFiles(v any, files map[string]bool) {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			matteFiles(item, files)
		}
	case map[string]any:
		for key, item := range v {
			if matte, ok := item.(map[string]any); ok && key == "matte" {
				if file, ok := matte["file"].(string); ok {
					if file = filepath.Clean(file); strings.HasPrefix(file, ".dalcy/") {
						files[file] = true
					}
				}
			}
			matteFiles(item, files)
		}
	}
}

func copyDemoFile(root *os.Root, source, destination string, remaining *int64) error {
	in, err := root.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > *remaining {
		return errors.New("demo files must be regular and total at most 1 GiB")
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	written, err := io.Copy(out, io.LimitReader(in, *remaining+1))
	*remaining -= written
	if err == nil && *remaining < 0 {
		err = errors.New("demo files exceed 1 GiB")
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}
