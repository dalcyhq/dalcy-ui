package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// agentEtc are the /etc entries the agent sees beyond the common ones: Claude needs them to reach its service.
var agentEtc = []string{"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/host.conf", "/etc/gai.conf",
	"/etc/ssl", "/etc/ca-certificates", "/etc/passwd", "/etc/group"}

// AgentConfig names what the agent profile mounts besides the folder.
type AgentConfig struct {
	Home   string // the user's home folder, HOME inside the sandbox; only its .claude tree is shown
	Claude string // the claude program as found on PATH; a link is recreated inside the sandbox
	Bridge string // the dalcy-ui program, shown read-only so that Claude can start `dalcy-ui mcp`
	State  string // a file dalcy-ui owns, mounted writable as ~/.claude.json in place of the user's
}

// SessionDir is the name of Claude's session folder for folder under ~/.claude/projects.
func SessionDir(folder string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, folder)
}

// AgentCommand checks the agent profile's mount sources and returns the command that runs cfg.Claude with args inside
// it, with the folder read-only as working directory. The profile shows Claude's program, ~/.claude read-only, its
// token file and this folder's session folder writable, and has the host network. The caller sets the command's
// standard streams, starts it, and calls release once it has started or failed to. It returns a *RefusedError when a
// mount source is a symlink, not the expected kind, or another user's.
func (l *Launcher) AgentCommand(ctx context.Context, cfg AgentConfig, folder string, args ...string) (*exec.Cmd,
	func(), error) {
	var files []*os.File
	var mounts, points []string
	release := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	// bind passes f to bubblewrap and mounts it at dst.
	bind := func(kind, dst string, f *os.File, err error) error {
		if err != nil {
			return err
		}
		files, points = append(files, f), append(points, dst)
		mounts = append(mounts, kind, fdPath(len(files)-1), dst)
		return nil
	}
	root, err := openDir(folder)
	if err := bind("--ro-bind", folder, root, err); err != nil {
		return nil, release, err
	}
	prog, err := filepath.EvalSymlinks(cfg.Claude)
	if err != nil {
		return nil, release, fmt.Errorf("sandbox: %w", err)
	}
	if share := filepath.Join(cfg.Home, ".local", "share", "claude"); strings.HasPrefix(prog, share+"/") {
		d, err := openDir(share)
		if err := bind("--ro-bind", share, d, err); err != nil {
			return nil, release, err
		}
	} else {
		mounts = append(mounts, "--ro-bind", prog, prog)
	}
	run := prog
	if prog != cfg.Claude && strings.HasPrefix(cfg.Claude, cfg.Home+"/") {
		mounts, run = append(mounts, "--symlink", prog, cfg.Claude), cfg.Claude
	}
	claudeDir := filepath.Join(cfg.Home, ".claude")
	dir, err := openDir(claudeDir)
	if err := bind("--ro-bind", claudeDir, dir, err); err != nil {
		return nil, release, err
	}
	// Without a token file Claude is not signed in, and says so itself.
	cred := filepath.Join(claudeDir, ".credentials.json")
	if _, err := os.Lstat(cred); !errors.Is(err, fs.ErrNotExist) {
		f, err := openChild(dir, ".credentials.json", false, false)
		if err := bind("--bind", cred, f, err); err != nil {
			return nil, release, err
		}
	}
	projects, err := openChild(dir, "projects", true, true)
	if err != nil {
		return nil, release, err
	}
	name := SessionDir(folder)
	sessions, err := openChild(projects, name, true, true)
	_ = projects.Close()
	if err := bind("--bind", filepath.Join(claudeDir, "projects", name), sessions, err); err != nil {
		return nil, release, err
	}
	bridge, err := filepath.EvalSymlinks(cfg.Bridge)
	if err != nil {
		return nil, release, fmt.Errorf("sandbox: %w", err)
	}
	mounts = append(mounts, "--bind", cfg.State, filepath.Join(cfg.Home, ".claude.json"),
		"--ro-bind", bridge, bridge)
	checks, err := identities(files, points...)
	if err != nil {
		return nil, release, err
	}
	b := box{home: cfg.Home, etc: agentEtc, mounts: mounts, net: true, checks: checks, env: [][2]string{{"HOME", cfg.Home},
		{"PATH", filepath.Join(cfg.Home, ".local", "bin") + ":/usr/bin"}, {"TMPDIR", "/tmp"}, {"LANG", "C.UTF-8"},
		{"XDG_CACHE_HOME", "/tmp/cache"}}}
	cmd := exec.CommandContext(ctx, l.bwrap, b.args(folder, append([]string{run}, args...))...)
	cmd.Env = []string{}
	cmd.ExtraFiles = files
	return cmd, release, nil
}

// AgentRoots are the host paths the agent profile shows to Claude: the folder, Claude's program folder, ~/.claude,
// /usr and the /etc entries.
func AgentRoots(cfg AgentConfig, folder string) []string {
	return append([]string{folder, filepath.Join(cfg.Home, ".local", "share", "claude"), filepath.Join(cfg.Home,
		".claude"), "/usr"}, append(etcEntries, agentEtc...)...)
}

// Outside returns a *RefusedError when dir is one of roots or inside one. It resolves dir's deepest existing part and
// compares it and each of its parents with the roots by device and inode, so a symlink or a bind mount of a root is
// caught too.
func Outside(dir string, roots []string) error {
	ids := map[[2]uint64]string{}
	for _, r := range roots {
		if st, err := os.Stat(r); err == nil {
			s := st.Sys().(*syscall.Stat_t)
			ids[[2]uint64{uint64(s.Dev), s.Ino}] = r
		}
	}
	p := filepath.Clean(dir)
	for _, err := os.Lstat(p); err != nil && p != "/"; _, err = os.Lstat(p) {
		p = filepath.Dir(p)
	}
	p, err := filepath.EvalSymlinks(p)
	for err == nil {
		st, err := os.Stat(p)
		if err != nil {
			return refuse(dir, err.Error())
		}
		s := st.Sys().(*syscall.Stat_t)
		if r, ok := ids[[2]uint64{uint64(s.Dev), s.Ino}]; ok {
			return refuse(dir, "it is "+r+" or inside it, and Claude's sandbox shows "+r)
		}
		if p == "/" {
			return nil
		}
		p = filepath.Dir(p)
	}
	return refuse(dir, err.Error())
}
