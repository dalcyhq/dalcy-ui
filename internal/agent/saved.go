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

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

// The conversation keeps at most keep messages and keepBytes of message text, the newest; State.Hidden counts the
// older ones. Claude keeps them in its own session.
const keep, keepBytes = 200, 256 << 10

// saved is the file that keeps the conversation for a later dalcy-ui on the same folder.
type saved struct {
	ClaudeID string    `json:"claude_id"`
	Time     string    `json:"time"`
	Hidden   int       `json:"hidden"`
	Messages []Message `json:"messages"`
}

// claudeIDs are the session IDs dalcy-ui passes to --resume: never empty and never an option.
var claudeIDs = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// statePath is the folder's file in the state directory: the SHA-256 of the folder path in hex, so no folder name
// can name another file. It is an error when the state directory and a mount of Claude's sandbox, as AgentCommand
// builds it, are the same directory or one holds the other.
func (a *App) statePath() (string, error) {
	sum := sha256.Sum256([]byte(a.cfg.Folder))
	cmd, release, err := a.box.AgentCommand(context.Background(), a.cfg.Sandbox, a.cfg.Folder)
	defer release()
	if err == nil {
		err = sandbox.Outside(a.cfg.StateDir, sandbox.MountSources(cmd))
	}
	return filepath.Join(a.cfg.StateDir, hex.EncodeToString(sum[:])+".json"), err
}

// load reads the saved conversation, if any, and continues it: the next message resumes its Claude session. A file
// that cannot be read is not loaded, and the drawer says why.
func (c *conv) load() {
	if c.app.cfg.StateDir == "" {
		return
	}
	path, err := c.app.statePath()
	if err != nil {
		c.saveFailed = true
		c.notice("dalcy-ui does not save or resume conversations: " + err.Error())
		return
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var sv saved
	if err == nil {
		err = json.NewDecoder(io.LimitReader(f, 8<<20)).Decode(&sv)
		_ = f.Close()
	}
	if err == nil && !claudeIDs.MatchString(sv.ClaudeID) {
		err = fmt.Errorf("the Claude session ID %q is not one", sv.ClaudeID)
	}
	if err != nil {
		c.notice(fmt.Sprintf("The saved conversation in %s could not be read, so it was not continued: %v", path, err))
		return
	}
	c.claudeID, c.st.Hidden = sv.ClaudeID, sv.Hidden
	c.st.Messages = append(sv.Messages, Message{Role: "notice", Text: "Continuing the conversation saved at " +
		sv.Time + ". New conversation starts over."})
	c.trim()
}

// trim drops the oldest messages past keep or keepBytes, but never the newest, and counts them in Hidden.
func (c *conv) trim() {
	m := c.st.Messages
	i, size := len(m), 0
	for ; i > 0 && len(m)-i < keep; i-- {
		if size += len(m[i-1].Text); size > keepBytes && i < len(m) {
			break
		}
	}
	if i > 0 {
		c.st.Hidden += i
		c.st.Messages = slices.Clone(m[i:])
	}
}

// clear starts a new conversation, the only way to drop the Claude session: Claude stops, the messages go, and so does
// the saved file. It returns the HTTP status for the page and, when it refused, the reason.
func (c *conv) clear() (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return http.StatusGone, "the session ended"
	}
	c.stop("the user started a new conversation")
	c.st = State{Rev: c.st.Rev, Status: "idle", Messages: []Message{}, Requests: []*Request{}}
	c.claudeID = ""
	if path, err := c.app.statePath(); c.app.cfg.StateDir != "" && err == nil {
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			c.notice("dalcy-ui could not remove the saved conversation, so a later dalcy-ui continues it: " + err.Error())
		}
	}
	c.notice("New conversation: Claude starts without the earlier messages.")
	c.publish()
	return http.StatusNoContent, ""
}

// save writes the conversation for a later dalcy-ui: the Claude session and the newest messages, in a file only the
// user can read, replaced whole. When it cannot, the drawer says so once.
func (c *conv) save() {
	if c.app.cfg.StateDir == "" || c.claudeID == "" {
		return
	}
	b, _ := json.Marshal(saved{ClaudeID: c.claudeID, Time: time.Now().Format("2006-01-02 15:04"), Hidden: c.st.Hidden,
		Messages: c.st.Messages}) // saved always marshals; publish trimmed the messages
	path, err := c.app.statePath() // checked again once the directory exists
	if err == nil {
		err = os.MkdirAll(c.app.cfg.StateDir, 0o700)
		_, err2 := c.app.statePath()
		err = errors.Join(err, err2)
	}
	var f *os.File
	if err == nil {
		f, err = os.CreateTemp(c.app.cfg.StateDir, ".conversation-*") // mode 0600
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
	if err != nil && !c.saveFailed {
		c.saveFailed = true
		c.notice("dalcy-ui could not save the conversation, so a later dalcy-ui cannot resume it: " + err.Error())
	}
}
