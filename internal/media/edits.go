package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// offFile keeps the edits that are turned off. They are not in the project file, so dalcy leaves them out of every
// preview and render, and turning one on puts it back.
const offFile = ".dalcy/ui/off-edits.json"

const (
	editOp    = "op"
	editTrack = "track"
)

// OffEdit is one edit that is turned off: an op, or a track above the first video track.
type OffEdit struct {
	Key    string `json:"key"` // never used again, so a request cannot reach another edit
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"` // the track's name
	Title  string `json:"title"`          // the row's text, as the page showed it
	Detail string `json:"detail,omitempty"`
	At     int    `json:"at"` // for an op, how many of the project's ops come before it
	YAML   string `json:"yaml"`
	// After names what came before the edit, so it goes back to the same place: op hashes or track names.
	After []string `json:"after,omitempty"`
	// Moving is set while the edit goes between this list and the project file, see settle.
	Moving *moving `json:"moving,omitempty"`
}

// moving names the new project file, staged until it is renamed over the old one. On says the edit is turning on.
type moving struct {
	Staged string `json:"staged"`
	On     bool   `json:"on,omitempty"`
}

// stagedPrefix starts the name of a staged project file.
const stagedPrefix = ".dalcy/ui/edit-staged-"

// editRequest turns an edit off or on, or deletes it. Op is the op's index, Track a track's name, and Key a turned-off
// edit's number. An undo or redo of the last change names no edit.
type editRequest struct {
	Token, Seq    int64
	Key           string
	Revision      string
	Action        string // off, on, delete, undo or redo
	Op            *int
	Track         string
	Title, Detail string
}

// editRefusal is why an edit cannot change; the page shows it.
type editRefusal string

func (e editRefusal) Error() string { return string(e) }

const laterEdits = editRefusal("Delete the later cuts and layers first: their times count from after this cut.")

func (a *App) editPost(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var req editRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
		http.Error(w, "an edit request takes token and seq", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	if !a.current(w, s, req.Token) {
		a.mu.Unlock()
		return
	}
	_, newer := a.take(s, "edit", req.Token, req.Seq)
	a.mu.Unlock()
	if !newer {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	change := a.changeEdit
	if req.Action == "undo" || req.Action == "redo" {
		change = a.stepHistory
	}
	err := change(s, req)
	var refusal editRefusal
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errProjectChanged):
		a.kickProject(s)
		http.Error(w, "the project changed; try again", http.StatusConflict)
	case errors.As(err, &refusal):
		http.Error(w, refusal.Error(), http.StatusUnprocessableEntity)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// changeEdit replaces the project file only when dalcy check accepts the result and the project is still at the
// request's revision. A turned-off edit is saved before it leaves the project file, and forgotten only after it is back;
// in between it is marked as moving, so a change that stops halfway leaves it in one of the two places. A mark that a
// stopped change left is resolved and saved before anything else is written.
func (a *App) changeEdit(s *server.Session, req editRequest) error {
	// A request that ends while the change is written must not stop it halfway.
	ctx := s.Context()
	a.writes.Lock()
	defer a.writes.Unlock()
	owner := a.owner(s)
	if owner == nil {
		return errors.New("the session does not run")
	}
	var live []byte
	var mode os.FileMode
	var off []OffEdit
	err := a.inRoot(func(root *os.Root) (err error) {
		if live, mode, err = projectBytes(root); err != nil {
			return err
		}
		if off, err = readOff(ctx, root); err != nil {
			return err
		}
		off, err = resolveOff(root, off)
		return err
	})
	if err != nil {
		return err
	}
	if projectRevision(live) != req.Revision {
		return errProjectChanged
	}
	data, next, deletedTrack, err := editProject(live, off, req)
	if err != nil {
		return err
	}
	if data == nil { // only the turned-off list changes
		err := a.inRoot(func(root *os.Root) error {
			if err := writeOff(root, next); err != nil {
				return err
			}
			return forgetTrack(root, deletedTrack)
		})
		a.kickProject(s)
		return err
	}
	answer := a.checkCopy(ctx, s, data)
	if answer.err != "" {
		return editRefusal("dalcy refuses this change: " + answer.err)
	}
	err = a.inRoot(func(root *os.Root) error {
		temp := stagedPrefix + rand.Text()
		if err := root.MkdirAll(".dalcy/ui", 0700); err != nil {
			return err
		}
		staged, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		named := false // while the saved list names the staged file, it stays: it tells that the rename did not happen
		defer func() {
			if !named {
				_ = root.Remove(temp)
			}
		}()
		_, err = staged.Write(data)
		if err = errors.Join(err, staged.Chmod(mode), staged.Close()); err != nil {
			return err
		}
		listed := movingList(off, next, req, temp)
		if listed != nil {
			if err := writeOff(root, listed); err != nil {
				return err
			}
			named = true
			if err := a.interrupted("listed"); err != nil {
				return err
			}
		}
		current, _, err := projectBytes(root)
		if err == nil && projectRevision(current) != req.Revision {
			err = errProjectChanged
		}
		if err == nil {
			err = root.Rename(temp, projectFile)
		}
		if err != nil {
			if listed != nil {
				failed := writeOff(root, off)
				named = failed != nil
				err = errors.Join(err, failed)
			}
			return err
		}
		if err := a.interrupted("written"); err != nil {
			return err
		}
		if err := writeOff(root, next); err != nil {
			return err
		}
		return forgetTrack(root, deletedTrack)
	})
	if err != nil {
		return err
	}
	owner.commitProject(projectRevision(data), answer)
	return nil
}

// interrupted lets a test stop a change between its writes, as a process that ends there does.
func (a *App) interrupted(at string) error {
	if a.interrupt == nil {
		return nil
	}
	return a.interrupt(at)
}

// movingList is the turned-off list to save before the staged file replaces the project: the edit that moves is in it,
// marked. It is nil when no edit moves between the two.
func movingList(off, next []OffEdit, req editRequest, staged string) []OffEdit {
	var list []OffEdit
	var i int
	switch req.Action {
	case "off":
		list, i = slices.Clone(next), len(next)-1
	case "on":
		list, i = slices.Clone(off), slices.IndexFunc(off, func(e OffEdit) bool { return e.Key == req.Key })
	default:
		return nil
	}
	list[i].Moving = &moving{Staged: staged, On: req.Action == "on"}
	return list
}

// settle is the turned-off list as the project file has it. A marked edit moved if its staged file is gone, renamed
// over the project: later saves of the project do not change that answer.
func settle(root *os.Root, off []OffEdit) []OffEdit {
	var out []OffEdit
	for _, e := range off {
		if m := e.Moving; m != nil {
			_, err := root.Lstat(m.Staged)
			if moved := errors.Is(err, os.ErrNotExist); moved == m.On {
				continue
			}
			e.Moving = nil
		}
		out = append(out, e)
	}
	return out
}

// resolveOff saves the settled list and then removes the staged files that its marks named.
func resolveOff(root *os.Root, off []OffEdit) ([]OffEdit, error) {
	if !slices.ContainsFunc(off, func(e OffEdit) bool { return e.Moving != nil }) {
		return off, nil
	}
	settled := settle(root, off)
	if err := writeOff(root, settled); err != nil {
		return nil, err
	}
	for _, e := range off {
		if e.Moving != nil && strings.HasPrefix(e.Moving.Staged, stagedPrefix) {
			_ = root.Remove(e.Moving.Staged)
		}
	}
	return settled, nil
}

func readOff(ctx context.Context, root *os.Root) ([]OffEdit, error) {
	b, _, err := readRegular(ctx, root, offFile, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var off []OffEdit
	if err := json.Unmarshal(b, &off); err != nil {
		return nil, errors.New("the list of turned-off edits could not be read: " + offFile)
	}
	return off, nil
}

func writeOff(root *os.Root, off []OffEdit) error {
	b, err := json.Marshal(off)
	if err != nil {
		return err
	}
	if err := root.MkdirAll(".dalcy/ui", 0700); err != nil {
		return err
	}
	temp := ".dalcy/ui/off-edits-" + rand.Text()
	defer func() { _ = root.Remove(temp) }()
	if err := root.WriteFile(temp, b, 0600); err != nil {
		return err
	}
	return root.Rename(temp, offFile)
}

// forgetTrack drops the history line that says a deleted track was added.
func forgetTrack(root *os.Root, name string) error {
	if name == "" {
		return nil
	}
	b, err := root.ReadFile(appliedFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var h appliedHistory
	if err != nil || json.Unmarshal(b, &h) != nil {
		return err
	}
	drop := func(lines []string, ops []int, summaries []string, groups []int) ([]string, []int, []string, []int) {
		ops, summaries = append(ops, make([]int, len(lines))...), padSummaries(summaries, len(lines))
		groups = historyGroups(groups, len(lines), 0)
		var l, s []string
		var o, g []int
		for i, line := range lines {
			_, rest, added := strings.Cut(line, ": added name ")
			if added && strings.HasPrefix(line, "track ") && (rest == name || strings.HasPrefix(rest, name+", ")) {
				continue
			}
			l, o, s, g = append(l, line), append(o, ops[i]), append(s, summaries[i]), append(g, groups[i])
		}
		return l, o, s, g
	}
	h.Earlier, h.EarlierOps, h.EarlierSummaries, h.EarlierGroups = drop(h.Earlier, h.EarlierOps, h.EarlierSummaries,
		h.EarlierGroups)
	h.Added, h.AddedOps, h.AddedSummaries, h.AddedGroups = drop(h.Added, h.AddedOps, h.AddedSummaries, h.AddedGroups)
	return writeApplied(root, h)
}

// projectDoc is the parts of a project file that edits change, as YAML nodes so the rest is kept as written.
type projectDoc struct {
	doc         yaml.Node
	root        *yaml.Node
	ops, tracks []*yaml.Node
}

func parseProject(data []byte) (*projectDoc, error) {
	p := &projectDoc{}
	if err := yaml.Unmarshal(data, &p.doc); err != nil || len(p.doc.Content) == 0 ||
		p.doc.Content[0].Kind != yaml.MappingNode {
		return nil, editRefusal("the project file could not be read")
	}
	p.root = p.doc.Content[0]
	if n := nodeField(p.root, "ops"); n != nil && n.Kind == yaml.SequenceNode {
		p.ops = n.Content
	}
	if n := nodeField(p.root, "tracks"); n != nil && n.Kind == yaml.SequenceNode {
		p.tracks = n.Content
	}
	return p, nil
}

// set replaces a top-level list; an empty one is left out of the file.
func (p *projectDoc) set(key string, items []*yaml.Node) {
	for i := 0; i+1 < len(p.root.Content); i += 2 {
		if p.root.Content[i].Value != key {
			continue
		}
		if len(items) == 0 {
			p.root.Content = slices.Delete(p.root.Content, i, i+2)
			return
		}
		list := p.root.Content[i+1]
		if list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
			list.Style = 0
		}
		list.Kind, list.Tag, list.Value, list.Content = yaml.SequenceNode, "!!seq", "", items
		return
	}
	if len(items) > 0 {
		p.root.Content = append(p.root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items})
	}
}

func (p *projectDoc) bytes() ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(&p.doc), enc.Close()); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// extraTracks names the tracks that can be turned off: every named one but the first video track, which the program's
// length and times come from.
func (p *projectDoc) extraTracks() []string {
	var names []string
	base := false
	for _, track := range p.tracks {
		if !base && nodeValue(track, "kind") == "video" {
			base = true
			continue
		}
		if name := nodeValue(track, "name"); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func opHash(op *yaml.Node) string {
	var v any
	_ = op.Decode(&v)
	return projectRevision([]byte(canon(v)))
}

// timed reports whether an op's times count on the program the ops before it left.
func timed(op *yaml.Node) bool {
	name := nodeValue(op, "op")
	return name == "range.cut" || name == "layer.add"
}

func decodeOff(e OffEdit) (*yaml.Node, error) {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(e.YAML), &n); err != nil || len(n.Content) == 0 {
		return nil, editRefusal("the turned-off edit could not be read")
	}
	return n.Content[0], nil
}

// cutHolds reports whether an edit that follows op i has times that removing or restoring the cut would move.
func cutHolds(p *projectDoc, off []OffEdit, i int) bool {
	if nodeValue(p.ops[i], "op") != "range.cut" {
		return false
	}
	if slices.ContainsFunc(p.ops[i+1:], timed) {
		return true
	}
	hash := opHash(p.ops[i])
	return slices.ContainsFunc(off, func(e OffEdit) bool {
		n, err := decodeOff(e)
		return e.Kind == editOp && err == nil && timed(n) && slices.Contains(e.After, hash)
	})
}

// after is the place of the first item that follows every present item of names, at least low.
func after(present, names []string, low int) int {
	for i, name := range present {
		if slices.Contains(names, name) {
			low = max(low, i+1)
		}
	}
	return low
}

// editProject returns the project file and the turned-off list after the request. The file is nil when it does not
// change; deletedTrack names a track that is gone for good.
func editProject(live []byte, off []OffEdit, req editRequest) (data []byte, next []OffEdit, deletedTrack string,
	err error) {
	p, err := parseProject(live)
	if err != nil {
		return nil, nil, "", err
	}
	next = slices.Clone(off)
	var hashes, trackNames []string
	for _, op := range p.ops {
		hashes = append(hashes, opHash(op))
	}
	for _, track := range p.tracks {
		trackNames = append(trackNames, nodeValue(track, "name"))
	}
	gone := editRefusal("that edit is no longer there")
	keep := func(e OffEdit, item *yaml.Node) error {
		b, err := yaml.Marshal(item)
		if err != nil {
			return err
		}
		e.Key = rand.Text()
		e.YAML, e.Title, e.Detail = string(b), req.Title, req.Detail
		next = append(next, e)
		return nil
	}
	switch {
	case (req.Action == "off" || req.Action == "delete") && req.Op != nil:
		i := *req.Op
		if i < 0 || i >= len(p.ops) {
			return nil, nil, "", gone
		}
		if cutHolds(p, off, i) {
			return nil, nil, "", laterEdits
		}
		if req.Action == "off" {
			before := slices.Clone(hashes[:i])
			for _, e := range off {
				if n, err := decodeOff(e); err == nil && e.Kind == editOp && after(hashes, e.After, 0) <= i {
					before = append(before, opHash(n))
				}
			}
			if err := keep(OffEdit{Kind: editOp, After: before}, p.ops[i]); err != nil {
				return nil, nil, "", err
			}
		}
		p.set("ops", slices.Delete(slices.Clone(p.ops), i, i+1))
	case (req.Action == "off" || req.Action == "delete") && req.Track != "":
		i := slices.Index(trackNames, req.Track)
		if i < 0 || !slices.Contains(p.extraTracks(), req.Track) {
			return nil, nil, "", gone
		}
		if req.Action == "off" {
			before := slices.Clone(trackNames[:i])
			for _, e := range off {
				if e.Kind == editTrack && after(trackNames, e.After, 0) <= i {
					before = append(before, e.Name)
				}
			}
			if err := keep(OffEdit{Kind: editTrack, Name: req.Track, After: before}, p.tracks[i]); err != nil {
				return nil, nil, "", err
			}
		} else {
			deletedTrack = req.Track
		}
		p.set("tracks", slices.Delete(slices.Clone(p.tracks), i, i+1))
	case req.Action == "on" || req.Action == "delete":
		k := slices.IndexFunc(off, func(e OffEdit) bool { return e.Key == req.Key })
		if k < 0 {
			return nil, nil, "", gone
		}
		e := off[k]
		next = slices.Delete(next, k, k+1)
		if req.Action == "delete" {
			if e.Kind == editTrack {
				deletedTrack = e.Name
			}
			return nil, next, deletedTrack, nil
		}
		item, err := decodeOff(e)
		if err != nil {
			return nil, nil, "", err
		}
		if e.Kind == editTrack {
			if slices.Contains(trackNames, e.Name) {
				return nil, nil, "", editRefusal("another track is now named " + e.Name)
			}
			p.set("tracks", slices.Insert(slices.Clone(p.tracks), after(trackNames, e.After, min(1, len(p.tracks))),
				item))
			break
		}
		i := after(hashes, e.After, 0)
		if nodeValue(item, "op") == "range.cut" && slices.ContainsFunc(p.ops[i:], timed) {
			return nil, nil, "", laterEdits
		}
		p.set("ops", slices.Insert(slices.Clone(p.ops), i, item))
	default:
		return nil, nil, "", editRefusal("an edit is turned off, turned on or deleted")
	}
	data, err = p.bytes()
	return data, next, deletedTrack, err
}

// setOff is p.setOff on the app's folder. Without the folder the list stays as it was until the next read.
func (a *App) setOff(p *Project, data []byte, list snapshot) {
	_ = a.inRoot(func(root *os.Root) error {
		p.setOff(root, data, list)
		return nil
	})
}

// sameOff reports whether both show the same turned-off edits.
func (p *Project) sameOff(q Project) bool {
	return slices.Equal(p.Tracks, q.Tracks) && slices.EqualFunc(p.Off, q.Off, func(a, b OffEdit) bool {
		return a.Key == b.Key && a.At == b.At
	})
}

// setOff sets the turned-off edits, each at its place in data, the project's bytes, and the tracks that can be turned
// off. A list that cannot be read shows as empty; turning an edit off or on then says why.
func (p *Project) setOff(root *os.Root, data []byte, list snapshot) {
	p.Off, p.Tracks = nil, nil
	doc, err := parseProject(data)
	if err != nil {
		return
	}
	p.Tracks = doc.extraTracks()
	var off []OffEdit
	if json.Unmarshal(list.data, &off) != nil {
		return
	}
	off = settle(root, off)
	var hashes []string
	for _, op := range doc.ops {
		hashes = append(hashes, opHash(op))
	}
	for i := range off {
		off[i].At = after(hashes, off[i].After, 0)
	}
	p.Off = off
}
