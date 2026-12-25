package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// artifactTypes are the only file types the browser receives, with the type sent for each. It is never sniffed.
var artifactTypes = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".m4a": "audio/mp4", ".wav": "audio/wav", ".mp3": "audio/mpeg", ".aac": "audio/aac", ".flac": "audio/flac",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
}

// Session is one browser session. Its artifacts are reachable only with its cookie.
type Session struct {
	id         string
	csrf       string
	agentToken string // the bearer token of the agent's MCP bridge
	addr       string // the address that reaches the server from this machine
	root       *os.Root
	base       context.Context // ends when the server stops; ctx and the requests derive from it
	ctx        context.Context
	cancel     context.CancelCauseFunc
	emptyPage  atomic.Int64

	mu        sync.Mutex
	artifacts map[string]artifact
	ids       map[registered]string    // the artifact ID of each file registered
	subs      map[chan struct{}]string // wake channels of open event streams, with the page each named
	latest    map[string][]byte        // latest event message of each name
	vers      map[string]int           // how many times each name was published
	names     []string                 // event names in first-publish order
}

type artifact struct{ rel, ctype, name string } // name is a download's file name, "" for others

// registered names a file as it was when it was registered.
type registered struct {
	artifact
	dev, ino          uint64
	size, mtime, ctim int64
}

func newSession(base context.Context, root *os.Root) *Session {
	ctx, cancel := context.WithCancelCause(base)
	return &Session{id: randHex(32), csrf: randHex(32), agentToken: randHex(32), root: root, base: base, ctx: ctx,
		cancel: cancel, artifacts: map[string]artifact{}, ids: map[registered]string{}, subs: map[chan struct{}]string{},
		latest: map[string][]byte{}, vers: map[string]int{}}
}

// Root is the folder as the server opened it. It stays the same folder when the path is moved or replaced.
func (s *Session) Root() *os.Root { return s.root }

// Context is cancelled when the session ends or the server stops.
func (s *Session) Context() context.Context { return s.ctx }

// AgentEndpoint returns the server address and the bearer token that the agent's MCP bridge sends to this
// session's /agent/ routes.
func (s *Session) AgentEndpoint() (string, string) { return s.addr, s.agentToken }

// AgentEndpointFor returns a bearer token usable only by the named agent.
func (s *Session) AgentEndpointFor(name string) (string, string) {
	mac := hmac.New(sha256.New, []byte(s.agentToken))
	_, _ = mac.Write([]byte(name))
	return s.addr, hex.EncodeToString(mac.Sum(nil))
}

// AgentTokenMatches verifies the authorization for a bridge request.
func (s *Session) AgentTokenMatches(r *http.Request, token string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

// CSRF is the token the page sends in the X-Dalcy-CSRF header on writes.
func (s *Session) CSRF() string { return s.csrf }

// Register makes rel, a path relative to the folder, servable to this session and returns its URL. It refuses a type
// outside the artifact list, a path that leaves the folder (including through a symlink), and anything but a regular
// file. A file that did not change since keeps its URL.
func (s *Session) Register(rel string) (string, error) {
	url, _, err := s.register(rel, "")
	return url, err
}

// Download is Register for a file the page offers to save: its URL answers with Content-Disposition: attachment and
// the file name name. It also returns the file's size.
func (s *Session) Download(rel, name string) (string, int64, error) { return s.register(rel, name) }

func (s *Session) register(rel, name string) (string, int64, error) {
	ctype, ok := artifactTypes[strings.ToLower(path.Ext(rel))]
	if !ok {
		return "", 0, fmt.Errorf("server: %s is not a file type the UI serves", rel)
	}
	f, st, err := s.open(rel)
	if err != nil {
		return "", 0, err
	}
	_ = f.Close()
	file := registered{artifact: artifact{rel: rel, ctype: ctype, name: name}, size: st.Size(), mtime: st.ModTime().UnixNano()}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		file.dev, file.ino, file.ctim = uint64(sys.Dev), sys.Ino, sys.Ctim.Nano() //nolint:unconvert // Dev's type differs
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.ids[file]
	if id == "" {
		id = randHex(16)
		s.artifacts[id], s.ids[file] = file.artifact, id
	}
	return "/a/" + id, st.Size(), nil
}

// open opens rel through the folder's os.Root at request time, so a file replaced by a symlink that leaves the folder
// after registration is refused too. O_NONBLOCK keeps a named pipe from blocking the open; the type check follows.
func (s *Session) open(rel string) (*os.File, os.FileInfo, error) {
	f, err := s.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("server: %w", err)
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("server: %s is not a regular file", rel)
	}
	return f, st, nil
}

func (s *Session) serveArtifact(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	a, ok := s.artifacts[id]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, st, err := s.open(a.rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if a.name != "" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.name}))
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
}
