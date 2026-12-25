package agent

import (
	"io"
	"net/http"
	"os"
	"syscall"
)

type conversation struct {
	state              State
	id                 string
	detectionReview    bool
	saveFailed, noSave bool
	seen               string
}

func (c *conv) newState(name string) State {
	return State{Agent: name, Rev: c.st.Rev, Status: "idle", Messages: []Message{}, Requests: []*Request{},
		Unavailable: c.app.cfg.Unavailable}
}

func (c *conv) selectAgent(name string) {
	rev := c.st.Rev
	if c.st.Agent != "" {
		if c.history == nil {
			c.history = make(map[string]conversation)
		}
		c.history[c.st.Agent] = conversation{c.st, c.claudeID, c.detectionReview, c.saveFailed, c.noSave, c.seen}
	}
	if old, ok := c.history[name]; ok {
		delete(c.history, name)
		c.st, c.claudeID, c.detectionReview, c.saveFailed, c.noSave, c.seen =
			old.state, old.id, old.detectionReview, old.saveFailed, old.noSave, old.seen
		c.st.Rev = rev
		return
	}
	c.st, c.claudeID, c.detectionReview, c.saveFailed, c.noSave, c.seen = c.newState(name), "", false, false, false, ""
	if c.st.Unavailable[name] == "" {
		c.load()
	}
}

func (c *conv) agentEndpoint() (string, string) {
	if c.app.cfg.Unavailable == nil {
		return c.s.AgentEndpoint()
	}
	return c.s.AgentEndpointFor(c.st.Agent)
}

func (c *conv) staleAgent(name string) bool {
	return name != c.st.Agent && (name != "" || c.app.cfg.Unavailable != nil)
}

func (a *App) savedAgent() string {
	if a.cfg.StateDir == "" || a.Outside(a.cfg.StateDir) != nil {
		return ""
	}
	f, err := os.OpenFile(a.storagePath("-agent"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 7))
	name := string(b)
	if err != nil || name != "Claude" && name != "Codex" {
		return ""
	}
	return name
}

func (a *App) rememberAgent(name string) error {
	if a.cfg.StateDir == "" {
		return nil
	}
	return a.writeState(a.storagePath("-agent"), []byte(name))
}

func (a *App) switchAgent(name string) (int, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if name != "Claude" && name != "Codex" {
		return http.StatusBadRequest, "Choose Claude or Codex."
	}
	if name == a.selected {
		return http.StatusNoContent, ""
	}
	if a.cfg.Unavailable == nil {
		return http.StatusConflict, "This project uses " + a.selected + "."
	}
	if why := a.cfg.Unavailable[name]; why != "" {
		return http.StatusConflict, why
	}

	// Lock all conversations before checking any turn so a send cannot start partway through the switch.
	for _, c := range a.convs {
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	for _, c := range a.convs {
		if c.st.Status == "working" {
			return http.StatusConflict, "Wait for " + a.selected + " to finish the current turn."
		}
	}
	if err := a.rememberAgent(name); err != nil {
		return http.StatusInternalServerError, "dalcy-ui could not save the chat agent: " + err.Error()
	}
	a.selected = name
	for _, c := range a.convs {
		if !c.ended {
			c.stop("The agent switched to " + name + ".")
			c.selectAgent(name)
			c.publish()
		}
	}
	return http.StatusNoContent, ""
}
