package media

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// uploadExts are the file types the page may add to the folder: the ones phones record.
var uploadExts = map[string]struct{}{".mp4": {}, ".mov": {}, ".m4v": {}}

var errExists = errors.New("a file of that name is already in the folder")

// uploadRefusal says why name cannot be a new file at the top of the folder, or returns "".
func uploadRefusal(name string) string {
	switch {
	case name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "the file name is empty, longer than 255 bytes, or holds a character that is not text"
	case strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, "."):
		return "the file name must be a plain name that does not start with a dot"
	}
	if _, ok := uploadExts[strings.ToLower(path.Ext(name))]; !ok {
		return "only .mp4, .mov and .m4v files can be added"
	}
	return ""
}

// upload adds the request body to the folder as the file ?name=, for the page of ?token=, then lists, probes and
// sheets it. The body goes to .<name>.part first and is linked to name only when it is whole, so a cut upload leaves no
// media file. One upload runs at a time, and a name already in the folder is refused, before the copy and again at the
// link, so no file is ever replaced.
func (a *App) upload(w http.ResponseWriter, r *http.Request, s *server.Session) {
	q := r.URL.Query()
	token, _ := strconv.ParseInt(q.Get("token"), 10, 64)
	a.mu.Lock()
	ok := a.current(w, s, token)
	a.mu.Unlock()
	if !ok {
		return
	}
	name := q.Get("name")
	if why := uploadRefusal(name); why != "" {
		http.Error(w, why, http.StatusBadRequest)
		return
	}
	if !a.uploading.TryLock() {
		http.Error(w, "another file is being added; add one file at a time", http.StatusConflict)
		return
	}
	defer a.uploading.Unlock()
	var n int64
	part := "." + name + ".part"
	err := a.inRoot(func(root *os.Root) error {
		if _, err := root.Lstat(name); err == nil {
			return errExists
		}
		_ = root.Remove(part) // a cut upload's leftover; Remove takes a link itself, never what it points to
		f, err := root.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		n, err = io.Copy(f, r.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			// Link, unlike Rename, fails when name exists, so a file saved under name during the copy stays.
			if err = root.Link(part, name); errors.Is(err, fs.ErrExist) {
				err = errExists
			}
		}
		_ = root.Remove(part)
		return err
	})
	var tooBig *http.MaxBytesError
	switch {
	case errors.Is(err, errExists):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.As(err, &tooBig):
		http.Error(w, "the file is larger than "+strconv.FormatInt(server.MaxUpload>>30, 10)+" GiB",
			http.StatusRequestEntityTooLarge)
		return
	case err != nil:
		http.Error(w, "the file was not added: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.added(s, name, n)
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(map[string]any{"name": name, "size": n}) // a string and a number always marshal
	_, _ = w.Write(b)
}

// added puts a new file in the session's listing, unless the listing already holds it, and probes and sheets it.
func (a *App) added(s *server.Session, name string, size int64) {
	a.mu.Lock()
	l := a.lists[s]
	a.mu.Unlock()
	file := func(change func(f *File)) func() { // the file by name: the listing may be replaced meanwhile
		return func() {
			for i := range l.Files {
				if l.Files[i].Name == name {
					change(&l.Files[i])
				}
			}
		}
	}
	a.update(s, l, func() {
		for _, f := range l.Files {
			if f.Name == name {
				return
			}
		}
		l.Files = append(l.Files, File{Name: name, Size: size})
	})
	a.work.Go(func() {
		probe, perr := a.probe(s.Context(), name)
		a.update(s, l, file(func(f *File) { f.Probe, f.Error = probe, perr }))
		url, tiles, serr := "", json.RawMessage(nil), ""
		if perr == "" && hasPicture(probe) {
			url, tiles, serr = a.sheet(s, name)
		}
		a.update(s, l, file(func(f *File) { f.Sheet, f.Tiles, f.SheetErr, f.Done = url, tiles, serr, true }))
	})
}
