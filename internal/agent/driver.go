// Package agent drives the user's installed `claude` in the sandbox's agent profile and serves the chat page: Claude's
// replies as one streamed state, and the permission requests the user answers.
package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// allowedTools is exactly the tool list the launch must give Claude. Any other list means the installed Claude changed,
// and the session stops.
var allowedTools = []string{"Glob", "Grep", "Read", "mcp__dalcy__get_selection", "mcp__dalcy__propose_plan"}

const instruction = "You run inside dalcy-ui, a video editor, in the user's project folder, which you can read but " +
	"not change. Call get_selection to see what the user selected. To change the edit, call propose_plan with dalcy " +
	"ops; the user allows or declines each plan."

// Message is one line of the conversation. Role is user, assistant, tool (a tool Claude called) or notice (from
// dalcy-ui).
type Message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Request is a permission request the user answers. State is pending, allowed, declined or expired; an answer is
// accepted once, while pending, from the session that owns the conversation.
type Request struct {
	ID    string          `json:"id"`
	Tool  string          `json:"tool"`
	Input json.RawMessage `json:"input"`
	State string          `json:"state"`
	run   *run
	ctrl  string // Claude's request_id
}

// State is the whole chat as the page shows it. Status is idle, working, ready or stopped.
type State struct {
	Rev      int        `json:"rev"`
	Status   string     `json:"status"`
	Messages []Message  `json:"messages"`
	Requests []*Request `json:"requests"`
}

type run struct {
	in     io.WriteCloser
	cancel context.CancelFunc
}

// conv is one browser session's conversation. Its Claude process starts with the first message and again, resumed,
// after a restart.
type conv struct {
	app *App
	s   *server.Session

	mu       sync.Mutex
	st       State
	run      *run
	claudeID string
	ended    bool
}

func (c *conv) publish() {
	c.st.Rev++
	_ = c.s.Publish("chat", c.st) // State always marshals
}

func (c *conv) notice(text string) {
	c.st.Messages = append(c.st.Messages, Message{Role: "notice", Text: text})
}

func (r *run) write(v any) {
	b, _ := json.Marshal(v)
	_, _ = r.in.Write(append(b, '\n')) // a closed pipe means the process is gone; its exit is reported by read
}

func (r *run) respond(id string, allow bool, input json.RawMessage, why string) {
	resp := map[string]any{"behavior": "deny", "message": why}
	if allow {
		resp = map[string]any{"behavior": "allow", "updatedInput": input}
	}
	r.write(map[string]any{"type": "control_response",
		"response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
}

// send starts a turn. It returns the HTTP status for the page and, when it refused, the reason.
func (c *conv) send(text string) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.ended:
		return http.StatusGone, "the session ended"
	case c.st.Status == "working":
		return http.StatusConflict, "Claude is still answering"
	case c.run == nil:
		if err := c.start(); err != nil {
			c.notice("Claude could not start: " + err.Error())
			c.publish()
			return http.StatusInternalServerError, err.Error()
		}
	}
	c.st.Messages = append(c.st.Messages, Message{Role: "user", Text: text})
	c.st.Status = "working"
	c.publish()
	c.run.write(map[string]any{"type": "user", "session_id": "", "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": text}}}})
	return http.StatusNoContent, ""
}

// start launches Claude as design section 3.2 gives it, resuming the conversation when there was one.
func (c *conv) start() error {
	cfg := c.app.cfg.Sandbox
	f, err := os.CreateTemp("", "dalcy-ui-claude-*.json")
	if err != nil {
		return err
	}
	cfg.State = f.Name()
	_, err = f.WriteString("{}\n") // Claude refuses an empty configuration file
	_ = f.Close()
	addr, token := c.s.AgentEndpoint()
	mcp, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"dalcy": map[string]any{
		"command": cfg.Bridge, "args": []string{"mcp"},
		"env": map[string]string{"DALCY_UI_ADDR": addr, "DALCY_UI_TOKEN": token}}}})
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--restricted", "--tools", "Read,Glob,Grep", "--strict-mcp-config", "--mcp-config", string(mcp),
		"--permission-prompt-tool", "stdio", "--append-system-prompt", instruction}
	if c.app.cfg.Model != "" {
		args = append(args, "--model", c.app.cfg.Model)
	}
	if c.claudeID != "" {
		args = append(args, "--resume", c.claudeID)
	}
	// The run outlives a cancelled session just long enough to answer its pending requests (see stop).
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.s.Context()))
	cmd, release, aerr := c.app.box.AgentCommand(ctx, cfg, c.app.cfg.Folder, args...)
	var in io.WriteCloser
	var out io.ReadCloser
	var stderr capped
	if err = errors.Join(err, aerr); err == nil {
		in, _ = cmd.StdinPipe() // the pipes fail only on a started command
		out, _ = cmd.StdoutPipe()
		cmd.Stderr = &stderr
		err = cmd.Start()
	}
	release()
	if err != nil {
		cancel()
		_ = os.Remove(cfg.State)
		return err
	}
	r := &run{in: in, cancel: cancel}
	c.run = r
	go func() {
		c.read(r, out)
		err := cmd.Wait()
		cancel()
		_ = os.Remove(cfg.State)
		c.exited(r, err, string(stderr))
	}()
	r.write(map[string]any{"type": "control_request", "request_id": "init-" + rand.Text(),
		"request": map[string]any{"subtype": "initialize", "hooks": nil}})
	return nil
}

// line is the part of a stream-json line the driver reads.
type line struct {
	Type      string
	Subtype   string
	SessionID string `json:"session_id"`
	Tools     []string
	IsError   bool `json:"is_error"`
	Result    string
	HookName  string `json:"hook_name"`
	Message   struct{ Content json.RawMessage }
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype  string
		ToolName string `json:"tool_name"`
		Input    json.RawMessage
	}
}

func (c *conv) read(r *run, out io.Reader) {
	br := bufio.NewReader(out)
	for {
		b, err := br.ReadBytes('\n')
		var m line
		if json.Unmarshal(b, &m) == nil {
			c.handle(r, &m)
		}
		if err != nil {
			return
		}
	}
}

func (c *conv) handle(r *run, m *line) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run != r {
		return // a stopped run's last words
	}
	switch m.Type {
	case "system":
		switch m.Subtype {
		case "init":
			c.claudeID = m.SessionID
			if tools := slices.Sorted(slices.Values(m.Tools)); !slices.Equal(tools, allowedTools) {
				c.notice(fmt.Sprintf("the installed Claude offers the tools %s, not the ones dalcy-ui launched it with",
					strings.Join(tools, ", ")))
				c.stop("dalcy-ui stopped the session")
			}
		case "hook_started":
			c.notice("a hook ran in Claude's session: " + m.HookName)
		}
	case "assistant":
		var blocks []struct {
			Type, Text, Name string
			Input            json.RawMessage
		}
		_ = json.Unmarshal(m.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "text" {
				c.st.Messages = append(c.st.Messages, Message{Role: "assistant", Text: b.Text})
			} else if b.Type == "tool_use" {
				c.st.Messages = append(c.st.Messages, Message{Role: "tool", Text: b.Name + " " + string(b.Input)})
			}
		}
	case "result":
		c.claudeID, c.st.Status = m.SessionID, "ready"
		if m.IsError {
			c.notice("Claude's turn failed: " + m.Result)
		}
	case "control_request":
		if m.Request.Subtype == "can_use_tool" {
			c.permit(r, m.RequestID, m.Request.ToolName, m.Request.Input)
		}
	case "control_cancel_request":
		for _, q := range c.st.Requests {
			if q.run == r && q.ctrl == m.RequestID && q.State == "pending" {
				q.State = "expired"
			}
		}
	default:
		return
	}
	c.publish()
}

// permit applies the policy of design section 3.2: get_selection runs at once, a plan waits for the user, and every
// other tool is refused at once.
func (c *conv) permit(r *run, id, tool string, input json.RawMessage) {
	switch tool {
	case "mcp__dalcy__get_selection":
		r.respond(id, true, input, "")
	case "mcp__dalcy__propose_plan":
		c.st.Requests = append(c.st.Requests, &Request{ID: rand.Text(), Tool: tool, Input: input, State: "pending",
			run: r, ctrl: id})
	default:
		r.respond(id, false, nil, "dalcy-ui does not allow "+tool)
		c.notice(fmt.Sprintf("Claude asked to use %s; dalcy-ui does not allow it", tool))
	}
}

// answer answers a pending request. It returns the HTTP status for the page and, when it refused, the reason.
func (c *conv) answer(id string, allow bool) (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range c.st.Requests {
		if q.ID != id {
			continue
		}
		if q.State != "pending" {
			return http.StatusConflict, "this request is " + q.State
		}
		q.run.respond(q.ctrl, allow, q.Input, "The user declined this plan.")
		q.State = map[bool]string{true: "allowed", false: "declined"}[allow]
		c.publish()
		return http.StatusNoContent, ""
	}
	return http.StatusNotFound, "no such request"
}

// stop ends the running Claude. Its pending requests are answered deny while the process is still alive and marked
// expired, so they are never answered again. The process gets two seconds to read the answers before it is killed.
func (c *conv) stop(why string) {
	r := c.run
	if r == nil {
		return
	}
	for _, q := range c.st.Requests {
		if q.run == r && q.State == "pending" {
			r.respond(q.ctrl, false, nil, "The request expired: "+why)
			q.State = "expired"
		}
	}
	_ = r.in.Close()
	time.AfterFunc(2*time.Second, r.cancel)
	c.run, c.st.Status = nil, "stopped"
	c.notice(why)
}

// exited records a Claude process that ended by itself; its pending requests expire.
func (c *conv) exited(r *run, err error, stderr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run == r {
		c.stop(strings.TrimSpace(fmt.Sprintf("Claude stopped (%v). %s", err, stderr)))
		c.publish()
	}
}

// capped keeps the first 2 KB of Claude's error output. It is read only after the process was waited for.
type capped []byte

func (b *capped) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), max(0, 2048-len(*b)))]...)
	return len(p), nil
}
