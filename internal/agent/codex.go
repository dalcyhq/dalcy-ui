package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"path/filepath"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

func (c *conv) approveCodexPlan(ctx context.Context, active *run, tool string, input json.RawMessage) bool {
	c.mu.Lock()
	if c.ended || active == nil || c.run != active || c.st.Status != "working" {
		c.mu.Unlock()
		return false
	}
	q := &Request{ID: rand.Text(), Tool: "mcp__dalcy__" + tool, Input: input, State: "pending",
		run: c.run, decision: make(chan bool, 1)}
	c.st.Requests = append(c.st.Requests, q)
	c.publish()
	c.mu.Unlock()
	select {
	case allow := <-q.decision:
		c.mu.Lock()
		defer c.mu.Unlock()
		return allow && c.run == q.run && c.st.Status == "working" && ctx.Err() == nil
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		if q.State == "pending" {
			q.State = "expired"
			c.publish()
		}
		return false
	}
}

type codexRun struct {
	pending string // first prompt waits for thread/start or thread/resume
}

func (r *run) rpc(id int, method string, params map[string]any) {
	r.write(map[string]any{"id": id, "method": method, "params": params})
}

func (c *conv) codexSend(r *run, text string) {
	if !r.inited {
		r.codex.pending = text
		return
	}
	r.rpc(3, "turn/start", map[string]any{"threadId": c.claudeID,
		"input": []map[string]string{{"type": "text", "text": text}}})
}

func (c *conv) codexThread(r *run) {
	addr, token := c.agentEndpoint()
	bridge, err := filepath.EvalSymlinks(c.app.cfg.Sandbox.Bridge)
	if err != nil {
		c.stop("Codex could not find the dalcy bridge: " + err.Error())
		c.publish()
		return
	}
	folder := c.app.cfg.Folder
	_, runtime, err := sandbox.CodexProgram(c.app.cfg.Sandbox.Codex)
	if err != nil {
		c.stop("Codex could not find its runtime: " + err.Error())
		c.publish()
		return
	}
	filesystem := map[string]string{":root": "deny", ":minimal": "read", folder: "read", runtime: "read"}
	if r.editDir != "" {
		filesystem[filepath.Join(folder, sandbox.AgentEditDir)] = "write"
	}
	config := map[string]any{
		"mcp_servers": map[string]any{"dalcy": map[string]any{
			"command": bridge, "args": []string{"mcp"}, "required": true,
			"default_tools_approval_mode": "approve", // dalcy-ui itself approves plan calls
			"env":                         map[string]string{"DALCY_UI_ADDR": addr, "DALCY_UI_TOKEN": token},
		}},
		"default_permissions": "dalcy_ui",
		"permissions": map[string]any{"dalcy_ui": map[string]any{
			"filesystem": filesystem,
			"network":    map[string]bool{"enabled": false},
		}},
		"projects":          map[string]any{folder: map[string]string{"trust_level": "untrusted"}},
		"features":          map[string]bool{"apps": false, "hooks": false},
		"web_search":        "disabled",
		"allow_login_shell": false,
	}
	params := map[string]any{"cwd": folder, "approvalPolicy": "never", "config": config,
		"developerInstructions": c.prompt(r.editDir != "")}
	if c.app.cfg.Model != "" {
		params["model"] = c.app.cfg.Model
	}
	if r.resumed {
		params["threadId"] = c.claudeID
		r.rpc(2, "thread/resume", params)
		return
	}
	r.rpc(2, "thread/start", params)
}

type codexEvent struct {
	ID     json.RawMessage
	Method string
	Error  *struct{ Message string }
	Result struct{ Thread struct{ ID string } }
	Params struct {
		ThreadID, ItemID, Delta string
		Item                    struct{ ID, Type, Text, Server, Tool string }
		Turn                    struct {
			Status string
			Error  *struct{ Message string }
		}
	}
}

func (c *conv) readCodex(r *run, b []byte) {
	var m codexEvent
	if json.Unmarshal(b, &m) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run != r {
		return
	}
	switch {
	case m.Method != "" && m.ID != nil:
		r.write(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "Request refused by dalcy-ui"}})
		return
	case m.Error != nil:
		if string(m.ID) == "3" {
			c.st.Status = "ready"
			c.notice("Codex could not start the turn: " + m.Error.Message)
		} else {
			why := "Codex could not open the conversation: " + m.Error.Message
			if string(m.ID) == "2" && r.resumed {
				c.st.Lost = true
				why += " Start a New conversation to go on."
			}
			c.stop(why)
		}
	case string(m.ID) == "1":
		r.write(map[string]string{"method": "initialized"})
		c.codexThread(r)
		return
	case string(m.ID) == "2":
		id := m.Result.Thread.ID
		if !claudeIDs.MatchString(id) || (r.resumed && id != c.claudeID) {
			c.st.Lost = r.resumed
			c.stop("Codex returned an unexpected thread ID.")
			break
		}
		c.claudeID, r.inited = id, true
		c.codexSend(r, r.codex.pending)
		r.codex.pending = ""
		return
	case m.Params.ThreadID == c.claudeID && r.inited && c.st.Status == "working":
		switch m.Method {
		case "item/agentMessage/delta":
			c.codexText(m.Params.ItemID, m.Params.Delta, true)
		case "item/completed":
			item := m.Params.Item
			if item.Type == "agentMessage" {
				c.codexText(item.ID, item.Text, false)
			} else if item.Type == "mcpToolCall" && item.Server == "dalcy" {
				c.st.Messages = append(c.st.Messages, Message{Role: "tool", Text: item.Tool})
			} else {
				return
			}
		case "turn/completed":
			c.expireRequests(r, "Codex finished the turn")
			c.settle()
			if m.Params.Turn.Status == "completed" && r.revision != "" && c.finishEdit(r) {
				return
			}
			c.st.Status = "ready"
			if failure := m.Params.Turn.Error; failure != nil {
				c.notice("Codex's turn failed: " + failure.Message)
			}
			c.save()
		default:
			return
		}
	default:
		return
	}
	c.publish()
}

func (c *conv) codexText(id, text string, partial bool) {
	for i := len(c.st.Messages) - 1; i >= 0; i-- {
		m := &c.st.Messages[i]
		if m.item == id && id != "" {
			if partial {
				m.Text += text
			} else {
				m.Text, m.Partial = text, false
			}
			return
		}
	}
	c.st.Messages = append(c.st.Messages, Message{Role: "assistant", Text: text, Partial: partial, item: id})
}
