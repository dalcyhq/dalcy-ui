package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

// The conversation keeps at most keep messages and keepBytes of message text, the newest; State.Hidden counts the
// older ones. Claude keeps them in its own session.
const keep, keepBytes = 200, 256 << 10

// cutLine starts a newest message longer than keepBytes, of which only the end is kept.
const cutLine = "[The start of this message is kept by Claude but not shown here.]\n"

// saved is the file that keeps the conversation for a later dalcy-ui on the same folder.
type saved struct {
	ClaudeID         string            `json:"claude_id,omitempty"`
	CodexID          string            `json:"codex_id,omitempty"`
	Time             string            `json:"time"`
	Hidden           int               `json:"hidden"`
	Messages         []Message         `json:"messages"`
	DetectionReview  bool              `json:"detection_review,omitempty"`
	MosaicTarget     string            `json:"mosaic_target,omitempty"`
	MosaicDetections []mosaicDetection `json:"mosaic_detections,omitempty"`
	MosaicNeedsPlan  bool              `json:"mosaic_needs_plan,omitempty"`
	Seen             string            `json:"seen,omitempty"`
}

// claudeIDs are the session IDs dalcy-ui passes to --resume: never empty and never an option.
var claudeIDs = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// stateFile is the conversation file for the project and its current agent.
func (c *conv) stateFile() string {
	a := c.app
	var suffix string
	switch {
	case c.st.Agent == "Codex":
		suffix = "-codex"
	case a.cfg.Sandbox.SessionRoot != "":
		// These conversations use the hashed Claude directories. Old resume IDs point to the legacy mount.
		suffix = "-claude"
	}
	return a.storagePath(suffix + ".json")
}

func (a *App) storagePath(suffix string) string {
	key := a.cfg.Folder
	if a.projectID != "" {
		key += "\x00" + a.projectID
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(a.cfg.StateDir, hex.EncodeToString(sum[:])+suffix)
}

// Outside refuses a dir that is, holds or is inside a mount of Claude's sandbox.
func (a *App) Outside(dir string) error {
	names := []string{"Claude", "Codex"}
	if a.cfg.Unavailable == nil {
		names = []string{a.selected}
	}
	for _, name := range names {
		if a.cfg.Unavailable[name] != "" {
			continue
		}
		cmd, release, err := a.box.AgentCommand(context.Background(), a.profile(name), a.cfg.Folder)
		if err == nil {
			err = sandbox.Outside(dir, sandbox.MountSources(cmd))
		}
		release()
		if err != nil {
			return err
		}
	}
	return nil
}

// load reads the saved conversation, if any, and continues it: the next message resumes its Claude session. A file
// that cannot be read, or a path dalcy-ui cannot look at, is not loaded, and the drawer says why; it is not replaced
// either, so no message goes until the user starts a New conversation. Only a path known to be absent starts fresh.
// The drawer shows the saved messages as they were capped, with nothing added after them.
func (c *conv) load() {
	if c.app.cfg.StateDir == "" {
		return
	}
	path, err := c.stateFile(), c.app.Outside(c.app.cfg.StateDir)
	if err != nil {
		c.saveFailed, c.noSave = true, true
		c.notice("dalcy-ui does not save or resume conversations: " + err.Error())
		return
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) { // ENOTDIR: a parent is a file
		return
	}
	var sv saved
	if err == nil {
		err = json.NewDecoder(io.LimitReader(f, 8<<20)).Decode(&sv)
		_ = f.Close()
	}
	id := sv.ClaudeID
	if c.st.Agent == "Codex" {
		id = sv.CodexID
	}
	if err == nil && !claudeIDs.MatchString(id) {
		err = fmt.Errorf("the %s session ID %q is not one", c.st.Agent, id)
	}
	if err != nil {
		c.notice(fmt.Sprintf("The saved conversation in %s could not be read, so it was not continued: %v. Start a New "+
			"conversation to go on.", path, err))
		c.st.Lost = true
		return
	}
	c.claudeID, c.st.Hidden, c.st.Messages, c.detectionReview = id, sv.Hidden, sv.Messages, sv.DetectionReview
	c.mosaicTarget, c.mosaicDetections = sv.MosaicTarget, sv.MosaicDetections
	c.st.MosaicNeedsPlan, c.seen = sv.MosaicNeedsPlan, sv.Seen
	if c.st.Messages == nil {
		c.st.Messages = []Message{}
	}
	c.trim()
}

// trim drops the oldest messages past keep or keepBytes and counts them in Hidden. A newest message longer than
// keepBytes keeps only its end, after cutLine.
func (c *conv) trim() {
	m := c.st.Messages
	if n := len(m); n > 0 && len(m[n-1].Text) > keepBytes {
		t := m[n-1].Text[len(m[n-1].Text)-keepBytes+len(cutLine):]
		for len(t) > 0 && !utf8.RuneStart(t[0]) {
			t = t[1:]
		}
		m[n-1].Text = cutLine + t
	}
	i, size := len(m), 0
	for ; i > 0 && len(m)-i < keep; i-- {
		if size += len(m[i-1].Text); size > keepBytes {
			break
		}
	}
	if i > 0 {
		c.st.Hidden += i
		c.st.Messages = slices.Clone(m[i:])
	}
}

// clear starts a new conversation, the only way to drop the Claude session: the saved file goes first, then Claude
// stops and the messages go. While Claude answers, it clears only when the page confirmed. It returns the HTTP status
// for the page and, when it refused, the reason.
func (c *conv) clear(w http.ResponseWriter, agent string, confirmed bool) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.ended:
		return http.StatusGone, "the session ended"
	case c.staleAgent(agent):
		return http.StatusConflict, "The chat agent changed."
	case c.st.Status == "working" && !confirmed:
		w.Header().Set("X-Dalcy-Confirm-Agent", c.st.Agent)
		return http.StatusConflict, c.st.Agent + " is answering; click New conversation again to stop the reply and clear"
	}
	if err := c.unsave(); err != nil {
		return http.StatusInternalServerError, "dalcy-ui could not remove the saved conversation, so it kept the " +
			"conversation: " + err.Error()
	}
	c.stop("the user started a new conversation")
	c.st = c.newState(c.st.Agent)
	c.claudeID = ""
	c.detectionReview = false
	c.seen = ""
	c.mosaicTarget = ""
	c.mosaicDetections = nil
	c.notice("New conversation: " + c.st.Agent + " starts without the earlier messages.")
	c.publish()
	return http.StatusNoContent, ""
}

// unsave removes the saved conversation. When the state directory fails the mount check, a file there is not
// removed, and that is an error; without one there is nothing to remove, since save refuses such a directory too.
func (c *conv) unsave() error {
	if c.app.cfg.StateDir == "" {
		return nil
	}
	path, err := c.stateFile(), c.app.Outside(c.app.cfg.StateDir)
	if err == nil {
		err = os.Remove(path)
	} else if _, lerr := os.Lstat(path); errors.Is(lerr, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// save writes the conversation for a later dalcy-ui: the Claude session and the newest messages, in a file only the
// user can read, replaced whole. When it cannot, the drawer says so once.
func (c *conv) save() {
	if c.app.cfg.StateDir == "" || c.claudeID == "" || c.noSave {
		return
	}
	c.trim()
	sv := saved{Time: time.Now().Format("2006-01-02 15:04"), Hidden: c.st.Hidden,
		Messages: c.st.Messages, DetectionReview: c.detectionReview, MosaicTarget: c.mosaicTarget,
		MosaicDetections: c.mosaicDetections, MosaicNeedsPlan: c.st.MosaicNeedsPlan, Seen: c.seen}
	if c.st.Agent == "Codex" {
		sv.CodexID = c.claudeID
	} else {
		sv.ClaudeID = c.claudeID
	}
	b, _ := json.Marshal(sv) // saved always marshals
	if err := c.app.writeState(c.stateFile(), b); err != nil && !c.saveFailed {
		c.saveFailed = true
		c.notice("dalcy-ui could not save the conversation, so a later dalcy-ui cannot resume it: " + err.Error())
	}
}

func (a *App) writeState(path string, b []byte) error {
	err := a.Outside(a.cfg.StateDir)
	if err == nil {
		err = os.MkdirAll(a.cfg.StateDir, 0o700)
		err = errors.Join(err, a.Outside(a.cfg.StateDir))
	}
	var f *os.File
	if err == nil {
		f, err = os.CreateTemp(a.cfg.StateDir, ".conversation-*") // mode 0600
	}
	if err == nil {
		_, err = f.Write(b)
		err = errors.Join(err, f.Close())
		if err == nil {
			err = os.Rename(f.Name(), path)
		}
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}
	return err
}
