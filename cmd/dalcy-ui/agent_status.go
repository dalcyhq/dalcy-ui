package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

func agentAvailability(ctx context.Context, launcher *sandbox.Launcher, folder, name string, cfg sandbox.AgentConfig) string {
	args := []string{"login", "status"}
	if name == "Codex" {
		if cfg.Codex == "" {
			return "Codex CLI is not installed."
		}
		if err := sandbox.Outside(cfg.CodexState, []string{folder}); err != nil {
			return "Codex state cannot be used in this project."
		}
		if err := os.MkdirAll(cfg.CodexState, 0o700); err != nil {
			return "Codex state storage is unavailable."
		}
	} else {
		if cfg.Claude == "" {
			return "Claude CLI is not installed."
		}
		args = []string{"auth", "status"}
		f, err := os.CreateTemp("", "dalcy-ui-auth-*.json")
		if err != nil {
			return "Claude sign-in could not be checked."
		}
		cfg.State = f.Name()
		defer func() { _ = os.Remove(cfg.State) }()
		_, err = f.WriteString("{}\n")
		if errors.Join(err, f.Close()) != nil {
			return "Claude sign-in could not be checked."
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd, release, err := launcher.AgentCommand(ctx, cfg, folder, args...)
	defer release()
	if err == nil {
		err = cmd.Run()
		if err == nil {
			return ""
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "Sign in to " + name + " in the server's sandbox."
		}
	}
	return name + " sign-in could not be checked in the server's sandbox."
}
