package agent

import "net/http"

type conversation struct {
	state              State
	id                 string
	saveFailed, noSave bool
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
		c.history[c.st.Agent] = conversation{c.st, c.claudeID, c.saveFailed, c.noSave}
	}
	if old, ok := c.history[name]; ok {
		delete(c.history, name)
		c.st, c.claudeID, c.saveFailed, c.noSave = old.state, old.id, old.saveFailed, old.noSave
		c.st.Rev = rev
		return
	}
	c.st, c.claudeID, c.saveFailed, c.noSave = c.newState(name), "", false, false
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
	a.selected = name
	if a.cfg.OnSwitch != nil {
		a.cfg.OnSwitch(name)
	}
	for _, c := range a.convs {
		if !c.ended {
			c.stop("The agent switched to " + name + ".")
			c.selectAgent(name)
			c.publish()
		}
	}
	return http.StatusNoContent, ""
}
