package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

func (a *App) identity(ctx context.Context, tok *oauth2.Token) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.api+"/youtube/v3/channels?part=snippet&mine=true", nil)
	if err != nil {
		return ""
	}
	resp, err := a.conf.Client(ctx, tok).Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Items []struct {
			Snippet struct{ Title, CustomURL string }
		}
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || len(result.Items) == 0 {
		return ""
	}
	snippet := result.Items[0].Snippet
	if snippet.Title != "" && snippet.CustomURL != "" {
		return snippet.Title + " (" + snippet.CustomURL + ")"
	}
	return snippet.Title
}

func (a *App) signout(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var body struct{ Token int64 }
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !a.pages.Current(w, s, body.Token) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.up != nil && a.up.State == "uploading" {
		http.Error(w, "an upload is running", http.StatusConflict)
		return
	}
	a.generation++
	clear(a.pending)
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	tok, err := a.loadLocked()
	if err != nil {
		http.Error(w, "not signed in", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.revokeURL,
		strings.NewReader(url.Values{"token": {tok.RefreshToken}}.Encode()))
	if err == nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var resp *http.Response
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				err = errors.New("revocation failed")
			}
		}
	}
	if removeErr := os.Remove(filepath.Join(a.dir, tokenName)); removeErr != nil {
		http.Error(w, "could not remove the saved token", http.StatusInternalServerError)
		return
	}
	a.up = nil
	a.problem = ""
	if err != nil {
		a.problem = "Signed out locally; Google could not revoke the token."
	}
	w.WriteHeader(http.StatusNoContent)
}

// forgetRefused removes only the token that the failed upload used.
func (a *App) forgetRefused(tok *oauth2.Token) {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	current, err := a.loadLocked()
	if err == nil && current.RefreshToken == tok.RefreshToken {
		_ = os.Remove(filepath.Join(a.dir, tokenName))
	}
}
