// Package server is dalcy-ui's local HTTP boundary. It listens on loopback by default, turns a one-time launch token into a
// session cookie, checks Host and Origin on every request, requires a JSON body and a CSRF header on writes, sends no
// CORS headers, and serves files only as artifacts registered to one session.
//
// Panics in handlers are not recovered by this package beyond what net/http does.
package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrServerClosed is the controller's error after the Run context was cancelled.
var ErrServerClosed = errors.New("server: closed")

// App serves the routes of one opened folder. The server calls it only for requests that passed every check.
type App interface {
	// StartSession is called once when a browser exchanges the launch token for a session. It must return at once;
	// long work runs in its own goroutine and stops when s.Context() is done.
	StartSession(s *Session)
	// ServeSession answers every request that is not a server route. POST requests reaching it already carried the
	// same-origin Origin, a JSON content type and the session's CSRF header.
	ServeSession(w http.ResponseWriter, r *http.Request, s *Session)
}

// Server serves one folder. It holds only configuration; each Run has its own state.
type Server struct {
	folder string
	app    App
	listen Listen
	build  func(string) (ProjectApp, error)
	demo   bool
}

// New returns a server for an absolute folder path. app must not be nil.
func New(folder string, app App) *Server { return &Server{folder: folder, app: app} }

// WithListen returns a copy of s that listens as l says.
func (s *Server) WithListen(l Listen) *Server { c := *s; c.listen = l; return &c }

// WithDemo marks the startup project as a read-only demo.
func (s *Server) WithDemo(demo bool) *Server { c := *s; c.demo = demo; return &c }

// Controller is the handle of one running server.
type Controller struct {
	done      chan struct{}
	err       atomic.Pointer[error]
	addr      string
	launchURL string
}

// Done is closed when the server has fully stopped.
func (c *Controller) Done() <-chan struct{} { return c.done }

// Err is the reason the server stopped: ErrServerClosed after the Run context was cancelled.
func (c *Controller) Err() error {
	if p := c.err.Load(); p != nil {
		return *p
	}
	return nil
}

// Wait waits for the server to stop and returns Err.
func (c *Controller) Wait() error { <-c.done; return c.Err() }

// Addr reaches the server from this machine with a Host it accepts, such as 127.0.0.1:41234.
func (c *Controller) Addr() string { return c.addr }

// LaunchURL is the URL that starts the one browser session; its token works once.
func (c *Controller) LaunchURL() string { return c.launchURL }

type instance struct {
	app    App
	root   *os.Root
	port   int
	hosts  map[string]struct{} // the exact Host values accepted
	dial   string              // Addr
	token  string
	cookie string // the session cookie's name; browsers share loopback cookies across ports, so it names the port
	base   context.Context

	projectMu    sync.RWMutex // keeps requests on the same app and sessions through dispatch
	projectsRoot string
	projectsInfo os.FileInfo
	startup      string
	active       string
	version      string
	build        func(string) (ProjectApp, error)
	project      ProjectApp
	demo         bool

	users    map[string]struct{} // the Tailscale logins signed in by tailscale serve's identity header
	served   map[string]struct{} // the --allow-host names, which tailscale serve sends as Host without a port
	mu       sync.Mutex
	used     bool
	sessions map[string]*Session
	logins   map[string]*login // the session of each Tailscale login
}

// login is a Tailscale login's session; ready closes once the app started it.
type login struct {
	ss    *Session
	ready chan struct{}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b)
}

// Run opens the folder, listens as the Listen says and serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) (*Controller, error) {
	if s.demo && filepath.Clean(s.folder) == "/" {
		return nil, errors.New("server: the filesystem root cannot be the demo")
	}
	b, err := s.listen.parse()
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	root, err := os.OpenRoot(s.folder)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	project := ProjectApp{App: s.app}
	var projectsInfo os.FileInfo
	if s.build != nil {
		projectsInfo, err = os.Lstat(filepath.Dir(s.folder))
		if err == nil {
			project, err = s.build(s.folder)
		}
		if err != nil {
			_ = root.Close()
			return nil, err
		}
	}
	ln, err := net.Listen("tcp", b.addr)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("server: %w", err)
	}
	in := &instance{app: project.App, root: root, port: ln.Addr().(*net.TCPAddr).Port, token: randHex(32),
		build: s.build, project: project, projectsRoot: filepath.Dir(s.folder), projectsInfo: projectsInfo,
		startup: filepath.Base(s.folder),
		active:  filepath.Base(s.folder), version: randHex(16), demo: s.demo,
		sessions: map[string]*Session{}, users: map[string]struct{}{}, logins: map[string]*login{},
		served: map[string]struct{}{}}
	for _, u := range s.listen.TailscaleUsers {
		in.users[u] = struct{}{}
	}
	for _, n := range b.names {
		in.served[n] = struct{}{}
	}
	ctrl := &Controller{done: make(chan struct{})}
	if in.hosts, in.dial, ctrl.launchURL, err = b.hosts(strconv.Itoa(in.port), in.token); err != nil {
		_, _ = ln.Close(), root.Close()
		return nil, fmt.Errorf("server: %w", err)
	}
	ctrl.addr = in.dial
	in.cookie = fmt.Sprintf("dalcy_s_%d", in.port)
	base, cancel := context.WithCancel(ctx)
	in.base = base
	srv := &http.Server{Handler: in, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return in.base }}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	go func() {
		defer close(ctrl.done)
		var err error
		select {
		case <-ctx.Done():
			cancel()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if srv.Shutdown(shutdown) != nil {
				_ = srv.Close()
			}
			cancel()
			err = ErrServerClosed
		case err = <-served:
		}
		cancel()
		in.projectMu.Lock()
		defer in.projectMu.Unlock()
		if in.build != nil {
			in.project.Wait()
		}
		if in.root != nil {
			_ = in.root.Close()
		}
		ctrl.err.Store(&err)
	}()
	return ctrl, nil
}

func (in *instance) hostOK(h string) bool { _, ok := in.hosts[h]; return ok }

// originOK accepts only the request's own origin, the Host it was sent to, when hostOK (the one Host check) does, or
// its https origin for a request that tailscale serve proxied (servedOK).
func (in *instance) originOK(r *http.Request, o string) bool {
	return o == "http://"+r.Host && in.hostOK(r.Host) || o == "https://"+r.Host && in.servedOK(r)
}

// servedOK accepts a request that tailscale serve proxied over https for a signed-in login, to an --allow-host name.
func (in *instance) servedOK(r *http.Request) bool {
	_, ok := in.served[r.Host]
	return ok && in.tailscaleLogin(r) != ""
}

// tailscaleLogin is the Tailscale-User-Login of a request that tailscale serve proxied for a login on the
// --tailscale-user list, or "". Serve removes the header a browser sent and adds its own, so it is trusted only from
// loopback, where serve connects from; Funnel traffic and tagged devices carry none.
func (in *instance) tailscaleLogin(r *http.Request) string {
	login := r.Header.Get("Tailscale-User-Login")
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if _, ok := in.users[login]; !ok || err != nil || !ap.Addr().Unmap().IsLoopback() {
		return ""
	}
	return login
}

func isDocumentNavigation(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/" &&
		r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

func (in *instance) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A page on another name that resolves to 127.0.0.1 sends its own Host: refuse it (DNS rebinding).
	if !in.hostOK(r.Host) && !in.servedOK(r) {
		http.Error(w, "bad host", http.StatusForbidden)
		return
	}
	manage := in.build != nil && projectsPath(r)
	locked := true
	if manage && r.Method == http.MethodPost {
		if !in.projectMu.TryLock() {
			http.Error(w, "Wait for the current project request to finish.", http.StatusConflict)
			return
		}
		defer in.projectMu.Unlock()
	} else {
		in.projectMu.RLock()
		defer func() {
			if locked {
				in.projectMu.RUnlock()
			}
		}()
	}
	if strings.HasPrefix(r.URL.Path, "/agent/") {
		in.serveAgent(w, r)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !in.originOK(r, o) {
		http.Error(w, "bad origin", http.StatusForbidden)
		return
	}
	// Google's redirect back after a sign-in is a cross-site navigation; the app checks its state value instead.
	// A link to the app's top-level page is safe because it only reads state.
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" &&
		(r.Method != http.MethodGet || (r.URL.Path != OAuthCallback && !isDocumentNavigation(r))) {
		http.Error(w, "cross-site", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/launch" {
		in.launch(w, r)
		return
	}
	ss := in.session(r)
	if ss == nil {
		ss = in.identity(w, r)
	}
	if ss == nil {
		http.Error(w, "no session", http.StatusUnauthorized)
		return
	}
	w.Header().Set("X-Dalcy-Project", in.version)
	if in.build == nil {
		w.Header().Set("X-Dalcy-Project-Mode", "fixed")
	} else {
		w.Header().Set("X-Dalcy-Project-Mode", "managed")
	}
	if in.build != nil {
		if v := r.Header.Get("X-Dalcy-Project"); v != "" && v != in.version {
			http.Error(w, "The active project changed.", http.StatusConflict)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		limit := int64(64 << 10)
		if r.URL.Path == UploadPath {
			limit = MaxUpload
		}
		if !in.writeOK(w, r, ss) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch {
	case r.Method == http.MethodGet && len(r.URL.Path) > 3 && r.URL.Path[:3] == "/a/":
		ss.serveArtifact(w, r, r.URL.Path[3:])
	case r.Method == http.MethodGet && r.URL.Path == "/api/events":
		in.projectMu.RUnlock()
		locked = false
		ss.serveEvents(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/session/end":
		in.end(ss)
		w.WriteHeader(http.StatusNoContent)
	case manage:
		in.serveProjects(w, r, ss)
	default:
		if in.demo && in.active == in.startup && r.Method == http.MethodPost && demoWrite(r.URL.Path) {
			http.Error(w, "Make a demo copy first.", http.StatusConflict)
			return
		}
		in.app.ServeSession(w, r, ss)
	}
}

// AgentApp is an App that also answers the agent's MCP bridge.
type AgentApp interface {
	// ServeAgent answers a POST to an /agent/ route that carried the session's agent token.
	ServeAgent(w http.ResponseWriter, r *http.Request, s *Session)
}

// serveAgent answers the MCP bridge. A browser cannot reach these routes: a request with a cookie, an Origin or a
// Sec-Fetch-Site header is refused, and the bearer token only reaches the agent's sandbox.
func (in *instance) serveAgent(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		http.Error(w, "not for browsers", http.StatusForbidden)
		return
	}
	var ss *Session
	in.mu.Lock()
	for _, s := range in.sessions {
		_, claude := s.AgentEndpointFor("Claude")
		_, codex := s.AgentEndpointFor("Codex")
		if s.AgentTokenMatches(r, s.agentToken) || s.AgentTokenMatches(r, claude) || s.AgentTokenMatches(r, codex) {
			ss = s
		}
	}
	in.mu.Unlock()
	app, ok := in.app.(AgentApp)
	switch {
	case ss == nil:
		http.Error(w, "bad agent token", http.StatusUnauthorized)
	case r.Method != http.MethodPost || !ok:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	default:
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		app.ServeAgent(w, r, ss)
	}
}

// OAuthCallback is the redirect URI's path of the YouTube sign-in: a GET that may come from another site.
const OAuthCallback = "/oauth/youtube/callback"

// UploadPath takes a media file as the raw body, up to MaxUpload bytes; every other POST takes JSON up to 64 KiB.
const (
	UploadPath       = "/api/upload"
	MaxUpload  int64 = 8 << 30
)

// writeOK requires the same-origin Origin header, a JSON body (UploadPath: application/octet-stream), neither a type a
// cross-site form can send, and the CSRF header.
func (in *instance) writeOK(w http.ResponseWriter, r *http.Request, ss *Session) bool {
	if !in.originOK(r, r.Header.Get("Origin")) {
		http.Error(w, "origin required", http.StatusForbidden)
		return false
	}
	want := "application/json"
	if r.URL.Path == UploadPath {
		want = "application/octet-stream"
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != want {
		http.Error(w, want+" only", http.StatusUnsupportedMediaType)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Dalcy-CSRF")), []byte(ss.csrf)) != 1 {
		http.Error(w, "csrf", http.StatusForbidden)
		return false
	}
	return true
}

func (in *instance) session(r *http.Request) *Session {
	c, err := r.Cookie(in.cookie)
	if err != nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.sessions[c.Value]
}

// launch exchanges the one-time token for a session cookie and redirects to "/", which drops the token from the URL.
func (in *instance) launch(w http.ResponseWriter, r *http.Request) {
	in.mu.Lock()
	if in.used || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("t")), []byte(in.token)) != 1 {
		in.mu.Unlock()
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
	in.used = true
	ss := in.newSession()
	ss.addr = in.dial
	in.sessions[ss.id] = ss
	in.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: in.cookie, Value: ss.id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	in.app.StartSession(ss)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// identity signs in a request that tailscale serve proxied for a login on the --tailscale-user list (tailscaleLogin):
// it gives the request that login's session, started on first use, and its cookie. Every request of the login waits
// until the app started the session.
func (in *instance) identity(w http.ResponseWriter, r *http.Request) *Session {
	name := in.tailscaleLogin(r)
	if name == "" {
		return nil
	}
	in.mu.Lock()
	l := in.logins[name]
	if l == nil {
		l = &login{ss: in.newSession(), ready: make(chan struct{})}
		l.ss.addr, in.logins[name] = in.dial, l
		in.mu.Unlock()
		in.app.StartSession(l.ss)
		in.mu.Lock()
		in.sessions[l.ss.id] = l.ss // reachable by its cookie only once started
		close(l.ready)
	}
	in.mu.Unlock()
	<-l.ready
	http.SetCookie(w, &http.Cookie{Name: in.cookie, Value: l.ss.id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	return l.ss
}

// end forgets the session and cancels its context, which stops its event streams and jobs.
func (in *instance) end(ss *Session) {
	in.mu.Lock()
	delete(in.sessions, ss.id)
	for name, l := range in.logins {
		if l.ss == ss {
			delete(in.logins, name)
		}
	}
	in.mu.Unlock()
	ss.cancel(nil)
}

const (
	DefaultAddr   = "127.0.0.1:0" // the listen address when none is given: a random port on loopback
	maxAllowHosts = 16            // the most --allow-host names
	maxHostName   = 253           // the longest DNS name
)

var hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`) // labels of 1 to 63

// Listen is where the server listens, which extra Host names it accepts and which Tailscale logins it signs in.
type Listen struct {
	Addr       string   // ip:port; an empty or unspecified IP is every interface; empty Addr is DefaultAddr
	AllowHosts []string // names or IP addresses without a port; a listen address that is not loopback needs one
	// TailscaleUsers are the logins (such as alice@example.com) that tailscale serve's identity header signs in
	// without the launch token.
	TailscaleUsers []string
}

// Check reports what is wrong with l, in terms of the dalcy-ui flags.
func (l Listen) Check() error { _, err := l.parse(); return err }

type bound struct {
	addr  string
	ip    netip.Addr
	names []string
}

func (l Listen) parse() (bound, error) {
	b := bound{addr: cmp.Or(l.Addr, DefaultAddr), ip: netip.IPv4Unspecified()}
	host, port, err := net.SplitHostPort(b.addr)
	if pn, perr := strconv.ParseUint(port, 10, 16); err != nil || perr != nil || strconv.FormatUint(pn, 10) != port {
		return bound{}, fmt.Errorf("--listen %q: want ip:port, the port in plain decimal", b.addr)
	}
	if b.ip, err = netip.ParseAddr(cmp.Or(host, "0.0.0.0")); err != nil || b.ip.Is4In6() || b.ip.Zone() != "" {
		return bound{}, fmt.Errorf("--listen %q: the host must be an IP address, not a name, with no zone", b.addr)
	}
	if len(l.AllowHosts) > maxAllowHosts {
		return bound{}, fmt.Errorf("--allow-host: at most %d names", maxAllowHosts)
	}
	for _, h := range l.AllowHosts { // a browser keeps these as written; a last label like 0x7f or 1 would be IPv4
		ok := len(h) <= maxHostName && hostName.MatchString(h) && !strings.Contains("."+h, ".xn--")
		if ip, err := netip.ParseAddr(h); err == nil {
			ok = ip.String() == h && ip.Zone() == "" && !ip.Is4In6() && !ip.IsUnspecified()
		}
		if !ok {
			return bound{}, fmt.Errorf("--allow-host %q: want a lowercase DNS name whose last label starts with a letter, or a canonical IP", h)
		}
		b.names = append(b.names, h)
	}
	if !b.ip.IsLoopback() && len(b.names) == 0 {
		return bound{}, fmt.Errorf("--listen %s is not loopback: add --allow-host <name> for each browser name", b.addr)
	}
	_, _, _, err = b.hosts(port, "")
	return b, err
}

// hosts returns the exact Host values accepted on port, the server's address from here (loopback for an unspecified
// IP; the agent dials only this) and the launch URL, refused when either is unusable as written (port 80 is dropped).
func (b bound) hosts(p, token string) (map[string]struct{}, string, string, error) {
	names := append([]string(nil), b.names...)
	dial := "127.0.0.1:" + p
	if !b.ip.IsUnspecified() {
		dial, names = net.JoinHostPort(b.ip.String(), p), append(names, b.ip.String())
	}
	if b.ip.IsLoopback() || b.ip.IsUnspecified() {
		names = append(names, "127.0.0.1", "localhost")
	}
	set := map[string]struct{}{}
	for _, n := range names {
		set[net.JoinHostPort(n, p)] = struct{}{}
	}
	for _, hp := range []string{net.JoinHostPort(names[0], p), dial} {
		if u, err := url.Parse("http://" + hp); p == "80" || err != nil || u.Host != hp {
			return nil, "", "", fmt.Errorf("--listen %s: a browser or the agent could not use http://%s", b.addr, hp)
		}
	}
	return set, dial, "http://" + net.JoinHostPort(names[0], p) + "/launch?t=" + token, nil
}
