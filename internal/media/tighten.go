package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

var tightenLanguage = regexp.MustCompile(`^[a-z]{2,3}$`)

// Tighten makes a reviewable plan without modifying the current project.
func (a *App) Tighten(ctx context.Context, s *server.Session, revision, clip, language string) ([]byte, error) {
	if !tightenLanguage.MatchString(language) || len(clip) == 0 || len(clip) > 200 {
		return nil, errors.New("tighten needs a clip ID and a two- or three-letter language")
	}
	if revision == "" || a.Revision(s) != revision {
		return nil, errors.New("the project changed; get_selection gives the new revision")
	}
	model, mode := "", "silence-only"
	if models, ok := a.run.(interface{ WhisperModel(string) (string, error) }); ok && (language == "en" || language == "ja") {
		var err error
		model, err = models.WhisperModel(language)
		if err != nil {
			return nil, err
		}
	}
	args := []string{"tighten", "--clip", clip, "--language"}
	if model == "" && (language == "en" || language == "ja") {
		args = append(args, "und") // dalcy skips filler detection for languages without a filler list
	} else {
		args = append(args, language)
		if model != "" {
			args = append(args, "--model", model)
			mode = "fillers-and-silence"
		}
	}
	args = append(args, "--json")
	res, err := func() (sandbox.Result, error) {
		select {
		case a.queue <- struct{}{}:
			defer func() { <-a.queue }()
		case <-ctx.Done():
			return sandbox.Result{}, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return sandbox.Result{}, err
		}
		if a.Revision(s) != revision {
			return sandbox.Result{}, errors.New("the project changed while waiting to tighten")
		}
		return a.run.Run(ctx, sandbox.DalcyRead, a.folder, args...)
	}()
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, errors.New(diagnostic(res))
	}
	var out struct {
		Base  string            `json:"base_revision"`
		Steps []json.RawMessage `json:"steps"`
	}
	if json.Unmarshal(res.Stdout, &out) != nil || out.Base != revision {
		return nil, errors.New("the project changed while finding cuts")
	}
	if len(out.Steps) > 0 {
		c, _, msg := a.newCard(s, "agent", "Tighten "+clip, revision, nil, -1, false)
		if c == nil {
			return nil, errors.New(msg)
		}
		a.setCards(s, func() {})
		if _, err := a.finishPlan(s, c, res); err != nil {
			return nil, err
		}
	}
	result, err := json.Marshal(map[string]any{"mode": mode, "plan": json.RawMessage(res.Stdout)})
	if err != nil {
		return nil, fmt.Errorf("tighten result: %w", err)
	}
	return result, nil
}
