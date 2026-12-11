package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
)

// ProjectApp is a fresh app for one folder. Busy reports pending work. After cancelling every session, the server
// calls Wait to drain the app before starting sessions in another folder. Current checks the page token on writes.
type ProjectApp struct {
	App
	Busy    func() bool
	Wait    func()
	Current func(http.ResponseWriter, *Session, int64) bool
}

// NewProjects serves the startup folder and can open projects in sibling folders. Build prepares an app without
// starting any sessions. The server calls it for the startup folder and for each switch.
func NewProjects(folder string, build func(string) (ProjectApp, error)) *Server {
	return &Server{folder: folder, build: build}
}

const (
	projectName      = ".dalcy/ui/project-name"
	projectID        = ".dalcy/ui/project-id"
	projectNameLimit = 120
)

var slugSeparator = regexp.MustCompile(`[^\p{L}\p{N}]+`)

type projectEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Demo   bool   `json:"demo,omitempty"`
	Launch bool   `json:"launch,omitempty"`
}

type projectState struct {
	Active   string         `json:"active"`
	Version  string         `json:"version"`
	Projects []projectEntry `json:"projects"`
}

func projectsPath(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/projects", "/api/projects/create", "/api/projects/switch", "/api/projects/rename",
		"/api/projects/copy-demo", "/api/projects/delete":
		return true
	}
	return false
}

func (in *instance) listProjects() (projectState, error) {
	state := projectState{Active: in.active, Version: in.version, Projects: []projectEntry{}}
	entries, err := os.ReadDir(in.projectsRoot)
	if err != nil {
		return state, err
	}
	if in.startup == "/" {
		name := "/"
		if root, err := in.openProject(in.startup); err == nil {
			if stored := readProjectName(root); stored != "" {
				name = stored
			}
			_ = root.Close()
		}
		state.Projects = append(state.Projects, projectEntry{ID: in.startup, Name: name, Launch: true})
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") && entry.Name() != in.startup {
			continue
		}
		id := entry.Name()
		root, err := in.openProject(id)
		if err != nil {
			continue
		}
		name := readProjectName(root)
		edit, _ := root.Lstat("edit.dalcy.yaml")
		_ = root.Close()
		if name == "" && (id == in.startup || edit != nil && edit.Mode().IsRegular()) {
			name = id
		}
		if name != "" {
			state.Projects = append(state.Projects, projectEntry{
				ID: id, Name: name, Demo: in.demo && id == in.startup, Launch: id == in.startup,
			})
		}
	}
	return state, nil
}

func (in *instance) openProject(id string) (*os.Root, error) {
	parent, err := os.OpenRoot(in.projectsRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	if id == "/" {
		return parent.OpenRoot(".")
	}
	info, err := parent.Lstat(id)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("project folder is not a directory")
	}
	return parent.OpenRoot(id)
}

func readProjectName(root *os.Root) string {
	return readProjectText(root, projectName)
}

// ProjectID distinguishes a project created by the picker from other projects at the same path.
func ProjectID(folder string) string {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	return readProjectText(root, projectID)
}

func readProjectText(root *os.Root, path string) string {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, projectNameLimit+1))
	if err != nil || len(b) > projectNameLimit {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeProjectName(root *os.Root, name string) error {
	if err := root.MkdirAll(filepath.Dir(projectName), 0o700); err != nil {
		return err
	}
	tmp := projectName + "-" + randHex(16)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = f.WriteString(name)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, projectName)
}

func initProjectID(root *os.Root) error {
	if err := root.MkdirAll(filepath.Dir(projectID), 0o700); err != nil {
		return err
	}
	return root.WriteFile(projectID, []byte(randHex(16)), 0o600)
}

func (in *instance) serveProjects(w http.ResponseWriter, r *http.Request, ss *Session) {
	state, err := in.listProjects()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	path := r.URL.Path
	if r.Method == http.MethodGet && path == "/api/projects" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", ss.CSRF())
		_ = json.NewEncoder(w).Encode(state)
		return
	}
	if r.Method != http.MethodPost || path == "/api/projects" {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID, Name string
		Token    int64
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad project request", http.StatusBadRequest)
		return
	}
	if !in.project.Current(w, ss, req.Token) {
		return
	}
	if path == "/api/projects/copy-demo" {
		in.serveCopyDemo(w)
		return
	}
	if path == "/api/projects/delete" {
		in.deleteProject(w, req.ID, state)
		return
	}
	if path == "/api/projects/rename" && in.demo && req.ID == in.startup {
		http.Error(w, "Make a demo copy first.", http.StatusConflict)
		return
	}
	found := false
	for _, p := range state.Projects {
		found = found || p.ID == req.ID
	}
	if path != "/api/projects/create" && !found {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	if path == "/api/projects/switch" && req.ID == in.active {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if path != "/api/projects/rename" && in.project.Busy() {
		http.Error(w, "Wait for the current job or agent turn to finish.", http.StatusConflict)
		return
	}
	name := strings.TrimSpace(req.Name)
	if path != "/api/projects/switch" {
		if name == "" || len(name) > projectNameLimit || strings.ContainsFunc(name, unicode.IsControl) {
			http.Error(w, "Enter a project name of up to 120 bytes.", http.StatusBadRequest)
			return
		}
		for _, p := range state.Projects {
			if (path == "/api/projects/create" || p.ID != req.ID) && strings.EqualFold(p.Name, name) {
				http.Error(w, "A project already has that name.", http.StatusConflict)
				return
			}
		}
	}
	if path == "/api/projects/rename" {
		root, err := in.openProject(req.ID)
		if err == nil {
			defer func() { _ = root.Close() }()
			err = writeProjectName(root, name)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		in.publishProjects()
		w.WriteHeader(http.StatusNoContent)
		return
	}

	created := path == "/api/projects/create"
	id := req.ID
	if created {
		id = strings.Trim(slugSeparator.ReplaceAllString(strings.ToLower(name), "-"), "-")
		if id == "" {
			http.Error(w, "Include a letter or a number in the project name.", http.StatusBadRequest)
			return
		}
		if err := os.Mkdir(filepath.Join(in.projectsRoot, id), 0o700); err != nil {
			if errors.Is(err, os.ErrExist) {
				http.Error(w, "A folder already has that name.", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	folder := filepath.Join(in.projectsRoot, id)
	root, err := in.openProject(id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if created {
		if err := initProjectID(root); err != nil {
			_ = root.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := writeProjectName(root, name); err != nil {
			_ = root.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Keep the folder in the catalog even if opening it fails.
		in.publishProjects()
	}
	app, err := in.build(folder)
	if err != nil {
		_ = root.Close()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	in.activate(root, app, id, created)
	w.WriteHeader(http.StatusNoContent)
}

func (in *instance) publishProjects() {
	for _, session := range in.sessions {
		_ = session.Publish("projects", nil)
	}
}

type projectChange bool

func (projectChange) Error() string { return "the active project changed" }

// activate runs with projectMu held exclusively. Browser cookies stay valid while the project sessions, write
// credentials and artifact registrations are replaced.
func (in *instance) activate(root *os.Root, app ProjectApp, id string, created bool) {
	for _, ss := range in.sessions {
		ss.cancel(projectChange(created))
	}
	in.project.Wait()
	if in.root != nil {
		_ = in.root.Close()
	}
	in.root, in.app, in.project = root, app.App, app
	in.active, in.version = id, randHex(16)
	for id := range in.sessions {
		ss := in.newSession()
		ss.id, ss.addr = id, in.dial
		in.sessions[id] = ss
		in.app.StartSession(ss)
	}
	for _, l := range in.logins {
		l.ss = in.sessions[l.ss.id]
	}
}

func (in *instance) newSession() *Session {
	ss := newSession(in.base, in.root)
	if in.build != nil {
		_ = ss.Publish("project-open", in.version)
	}
	return ss
}
