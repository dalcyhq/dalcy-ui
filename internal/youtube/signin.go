// Package youtube signs dalcy-ui in to YouTube for the youtube.upload scope and keeps the token on this machine. The
// token never reaches the browser.
package youtube

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

const (
	scope     = "https://www.googleapis.com/auth/youtube.upload"
	readScope = "https://www.googleapis.com/auth/youtube.readonly"
	stateLife = 10 * time.Minute // how long a started sign-in waits for Google's answer
	tokenName = "youtube-token.json"
)

// Guard refuses a directory that Claude's sandbox can reach; *agent.App is one.
type Guard interface {
	Outside(dir string) error
}

// Pages refuses a request of a page that is not the session's newest, gives the saved name of the session's newest
// done final render (false when there is none), and opens that render inside the project folder (a nil file when
// there is none); *media.App is one.
type Pages interface {
	Current(w http.ResponseWriter, s *server.Session, token int64) bool
	Final(s *server.Session) (string, bool)
	OpenFinal(s *server.Session) (*os.File, string, error)
}

type Config struct {
	ClientFile string // a Web application client's JSON, as the Google Cloud console downloads it
	StateDir   string
	Guard      Guard // nil when Claude is not installed
	Pages      Pages
	API        string // YouTube's address; "" is https://youtube.googleapis.com
	RevokeURL  string // Google's token revocation endpoint
}

// App serves the sign-in routes and passes every other request to the next app.
type App struct {
	conf      *oauth2.Config
	dir       string
	guard     Guard
	pages     Pages
	api       string
	revokeURL string
	next      server.App
	work      sync.WaitGroup
	sent      atomic.Int64 // bytes of the running upload sent

	mu         sync.Mutex
	tokenMu    sync.Mutex
	generation uint64
	pending    map[string]pending // by state value
	problem    string             // why the last sign-in failed
	up         *Upload
}

// pending is a sign-in that only s may finish, once, before until.
type pending struct {
	s          *server.Session
	verifier   string
	until      time.Time
	generation uint64
}

// New reads the client file. cfg.Pages and next must not be nil.
func New(cfg Config, next server.App) (*App, error) {
	b, err := os.ReadFile(cfg.ClientFile)
	var conf *oauth2.Config
	if err == nil {
		conf, err = google.ConfigFromJSON(b, scope, readScope)
	}
	if err != nil {
		return nil, fmt.Errorf("--youtube-client: %w", err)
	}
	if u, err := url.Parse(conf.RedirectURL); err != nil || u.Scheme != "https" || u.Path != server.OAuthCallback {
		return nil, fmt.Errorf("--youtube-client: the first redirect URI must be https://<host>%s", server.OAuthCallback)
	}
	return &App{conf: conf, dir: cfg.StateDir, guard: cfg.Guard, pages: cfg.Pages, next: next,
		api:       cmp.Or(cfg.API, "https://youtube.googleapis.com"),
		revokeURL: cmp.Or(cfg.RevokeURL, "https://oauth2.googleapis.com/revoke"), pending: map[string]pending{}}, nil
}

// RedirectHost must reach dalcy-ui through tailscale serve.
func (a *App) RedirectHost() string { u, _ := url.Parse(a.conf.RedirectURL); return u.Host }

// Busy reports whether an upload is in progress.
func (a *App) Busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.up != nil && a.up.State == "uploading"
}

// Wait drains the upload after its session is cancelled.
func (a *App) Wait() { a.work.Wait() }

func (a *App) StartSession(s *server.Session) { a.next.StartSession(s) }

func (a *App) ServeAgent(w http.ResponseWriter, r *http.Request, s *server.Session) {
	if n, ok := a.next.(server.AgentApp); ok {
		n.ServeAgent(w, r, s)
		return
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (a *App) ServeSession(w http.ResponseWriter, r *http.Request, s *server.Session) {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/youtube":
		tok, err := a.load()
		a.mu.Lock()
		state := map[string]any{"signed_in": err == nil, "problem": a.problem}
		if err == nil {
			state["identity"] = tok.Extra("channel_identity")
		}
		if a.up != nil {
			up := *a.up
			up.Sent = a.sent.Load()
			state["upload"] = up
		}
		a.mu.Unlock()
		if name, ok := a.pages.Final(s); ok {
			state["final"] = name
		}
		if gerr := a.check(); gerr != nil {
			state["problem"] = "dalcy-ui does not keep a YouTube token: " + gerr.Error()
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", s.CSRF())
		writeJSON(w, state)
	case "POST /api/youtube/upload":
		a.uploadPost(w, r, s)
	case "POST /api/youtube/signin":
		var body struct{ Token int64 }
		if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
		} else if a.pages.Current(w, s, body.Token) {
			writeJSON(w, map[string]string{"url": a.start(s)})
		}
	case "POST /api/youtube/signout":
		a.signout(w, r, s)
	case "GET " + server.OAuthCallback:
		a.callback(w, r, s)
	default:
		a.next.ServeSession(w, r, s)
	}
}

// start records a sign-in of s and returns Google's consent URL for it, with PKCE.
func (a *App) start(s *server.Session) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	state, verifier, now := hex.EncodeToString(b), oauth2.GenerateVerifier(), time.Now()
	a.mu.Lock()
	for k, p := range a.pending {
		if now.After(p.until) {
			delete(a.pending, k)
		}
	}
	a.pending[state] = pending{s: s, verifier: verifier, until: now.Add(stateLife), generation: a.generation}
	a.mu.Unlock()
	return a.conf.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", "consent"))
}

// callback takes Google's answer only for a pending sign-in of this session, and saves the token.
func (a *App) callback(w http.ResponseWriter, r *http.Request, s *server.Session) {
	q := r.URL.Query()
	a.mu.Lock()
	p, ok := a.pending[q.Get("state")]
	delete(a.pending, q.Get("state"))
	a.mu.Unlock()
	if !ok || p.s != s || time.Now().After(p.until) {
		http.Error(w, "this YouTube sign-in is unknown, used, expired or from another session", http.StatusForbidden)
		return
	}
	err := errors.New("refused by Google: " + q.Get("error"))
	if q.Get("error") == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		var tok *oauth2.Token
		if tok, err = a.conf.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(p.verifier)); err == nil {
			tok = tok.WithExtra(map[string]any{"channel_identity": a.identity(ctx, tok)})
			a.mu.Lock()
			if p.generation != a.generation {
				err = errors.New("sign-in was cancelled by sign-out")
			} else {
				err = a.save(tok)
			}
			a.mu.Unlock()
		}
		cancel()
	}
	a.mu.Lock()
	a.problem = ""
	if err != nil {
		a.problem = "YouTube sign-in failed: " + err.Error()
	}
	a.mu.Unlock()
	// A redirect would keep the cross-site mark that the server refuses; the page's own link starts a same-origin load.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	_, _ = io.WriteString(w, `<!doctype html><meta name="viewport" content="width=device-width">`+
		`<p>YouTube sign-in finished. <a href="/">Back to dalcy-ui</a></p>`)
}

// save writes a new private file and renames it over the token, which replaces a symlink there instead of following it.
func (a *App) save(tok *oauth2.Token) error {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	return a.saveLocked(tok)
}

func (a *App) saveLocked(tok *oauth2.Token) error {
	if tok.RefreshToken == "" {
		return errors.New("no refresh token from Google")
	}
	b, _ := json.Marshal(struct {
		*oauth2.Token
		Identity any `json:"channel_identity,omitempty"`
	}{tok, tok.Extra("channel_identity")})
	if err := a.check(); err != nil {
		return err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(a.dir, ".youtube-token-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(a.dir, tokenName))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// load reads the saved token; an error means dalcy-ui is not signed in.
func (a *App) load() (*oauth2.Token, error) {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	return a.loadLocked()
}

func (a *App) loadLocked() (*oauth2.Token, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	var saved struct {
		oauth2.Token
		Identity string `json:"channel_identity"`
	}
	f, err := os.OpenFile(filepath.Join(a.dir, tokenName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the saved YouTube token is not a file readable only by the user")
	}
	err = json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&saved)
	if err == nil && saved.RefreshToken == "" {
		err = errors.New("the saved YouTube token has no refresh token")
	}
	return saved.WithExtra(map[string]any{"channel_identity": saved.Identity}), err
}

func (a *App) check() error {
	if a.guard == nil {
		return nil
	}
	return a.guard.Outside(a.dir)
}

func writeJSON(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v) // maps of strings, booleans and an Upload
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}
