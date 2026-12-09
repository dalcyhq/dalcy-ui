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
	"syscall"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

// keep is how many messages a saved conversation keeps, the newest.
const keep = 200

// Offer is a saved conversation that a new dalcy-ui offers to resume, with the time it was saved.
type Offer struct {
	Time     string `json:"time"`
	Messages int    `json:"messages"`
}

// saved is the file that keeps the conversation for a later dalcy-ui on the same folder.
type saved struct {
	ClaudeID string    `json:"claude_id"`
	Time     string    `json:"time"`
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

// offer reads the saved conversation, if any, and offers it. A file that cannot be read is not offered, and the
// drawer says why.
func (c *conv) offer() {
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
		c.notice(fmt.Sprintf("The saved conversation in %s could not be read, so it is not offered: %v", path, err))
		return
	}
	c.saved = &sv
	c.st.Resume = &Offer{Time: sv.Time, Messages: len(sv.Messages)}
}

// pick resumes the offered conversation, or drops the offer and starts a new one with the next message.
func (c *conv) pick(resume bool) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Resume == nil {
		return http.StatusConflict, "there is no saved conversation to resume"
	}
	if resume {
		c.claudeID = c.saved.ClaudeID
		c.st.Messages = append(append(c.st.Messages, c.saved.Messages...),
			Message{Role: "notice", Text: "Resumed the conversation saved at " + c.saved.Time + "."})
	}
	c.st.Resume, c.saved = nil, nil
	c.publish()
	return http.StatusNoContent, ""
}

// save writes the conversation for a later dalcy-ui: the Claude session and the newest messages, in a file only the
// user can read, replaced whole. When it cannot, the drawer says so once.
func (c *conv) save() {
	if c.app.cfg.StateDir == "" || c.claudeID == "" {
		return
	}
	b, _ := json.Marshal(saved{ClaudeID: c.claudeID, Time: time.Now().Format("2006-01-02 15:04"),
		Messages: c.st.Messages[max(0, len(c.st.Messages)-keep):]}) // saved always marshals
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
