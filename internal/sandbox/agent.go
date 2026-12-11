package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// agentEtc are the /etc entries the agent sees beyond the common ones: Claude needs them to reach its service.
var agentEtc = []string{"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/host.conf", "/etc/gai.conf",
	"/etc/ssl", "/etc/ca-certificates", "/etc/passwd", "/etc/group"}

// AgentConfig names what the agent profile mounts besides the folder.
type AgentConfig struct {
	Home        string // the user's home folder, HOME inside the sandbox; only its .claude tree is shown
	Claude      string // the claude program as found on PATH; a link is recreated inside the sandbox
	Bridge      string // the dalcy-ui program, shown read-only so that Claude can start `dalcy-ui mcp`
	State       string // a file dalcy-ui owns, mounted writable as ~/.claude.json in place of the user's
	EditDir     string // private directory holding the project copy and temporary siblings
	SessionRoot string // host storage for Claude's hashed project sessions
	Codex       string // selected instead of Claude when set
	CodexState  string
}

// AgentEditDir is the mount point for the private project copy, relative to the live folder.
const AgentEditDir = ".dalcy/agent-edit"

const codexHome = "/run/dalcy-ui-codex"

// SessionDir is the name of Claude's session folder for folder under ~/.claude/projects.
func SessionDir(folder string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, folder)
}

// AgentCommand checks the selected agent's mounts and builds a command with a read-only project folder. The caller
// sets the standard streams, starts the command, and calls release after the start attempt.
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
	if cfg.EditDir != "" {
		work, err := openChild(root, ".dalcy", true, true)
		if err != nil {
			return nil, release, err
		}
		point, err := openChild(work, filepath.Base(AgentEditDir), true, true)
		_ = work.Close()
		if err != nil {
			return nil, release, err
		}
		_ = point.Close()
		edit, err := openDir(cfg.EditDir)
		if err := bind("--bind", filepath.Join(folder, AgentEditDir), edit, err); err != nil {
			return nil, release, err
		}
	}
	if cfg.Codex != "" {
		run, runtime, err := CodexProgram(cfg.Codex)
		if err != nil {
			return nil, release, err
		}
		path := "/usr/bin"
		mounts = append(mounts, "--ro-bind", runtime, runtime)
		if run != runtime {
			node, err := exec.LookPath("node")
			if err != nil {
				return nil, release, err
			}
			native, err := filepath.EvalSymlinks(node)
			if err != nil {
				return nil, release, err
			}
			path = filepath.Dir(node) + ":" + path
			mounts = append(mounts, "--ro-bind", native, node)
		}
		if err := Outside(cfg.CodexState, []string{folder}); err != nil {
			return nil, release, err
		}
		dir, err := openDir(cfg.CodexState)
		if err := bind("--bind", codexHome, dir, err); err != nil {
			return nil, release, err
		}
		info, err := dir.Stat()
		if err != nil {
			return nil, release, err
		}
		if info.Mode().Perm() != 0o700 {
			return nil, release, refuse(cfg.CodexState, "Codex state must have mode 0700")
		}
		auth := filepath.Join(cfg.Home, ".codex", "auth.json")
		if private, err := os.Stat(filepath.Join(cfg.CodexState, "auth.json")); err != nil || private.Size() == 0 {
			if _, err := os.Lstat(auth); !errors.Is(err, fs.ErrNotExist) {
				if err := Outside(filepath.Dir(auth), []string{folder}); err != nil {
					return nil, release, err
				}
				parent, err := openDir(filepath.Dir(auth))
				if err != nil {
					return nil, release, err
				}
				f, err := openChild(parent, filepath.Base(auth), false, false)
				_ = parent.Close()
				if err := bind("--ro-bind", filepath.Join(codexHome, "auth.json"), f, err); err != nil {
					return nil, release, err
				}
			}
		}
		cmd, err := l.agentCmd(ctx, cfg, folder, run, path, mounts, points, files, args)
		return cmd, release, err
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
	sessions, err := agentSessions(cfg.SessionRoot, projects, folder)
	_ = projects.Close()
	projectsPath := filepath.Join(claudeDir, "projects")
	if cfg.SessionRoot != "" {
		mounts = append(mounts, "--tmpfs", projectsPath)
	}
	if err := bind("--bind", filepath.Join(projectsPath, SessionDir(folder)), sessions, err); err != nil {
		return nil, release, err
	}
	if cfg.SessionRoot != "" {
		mounts = append(mounts, "--remount-ro", projectsPath)
	}
	bridge, err := filepath.EvalSymlinks(cfg.Bridge)
	if err != nil {
		return nil, release, fmt.Errorf("sandbox: %w", err)
	}
	mounts = append(mounts, "--bind", cfg.State, filepath.Join(cfg.Home, ".claude.json"),
		"--ro-bind", bridge, bridge)
	cmd, err := l.agentCmd(ctx, cfg, folder, run, filepath.Join(cfg.Home, ".local", "bin")+":/usr/bin",
		mounts, points, files, args)
	return cmd, release, err
}

func (l *Launcher) agentCmd(ctx context.Context, cfg AgentConfig, folder, run, path string, mounts, points []string,
	files []*os.File, args []string) (*exec.Cmd, error) {
	if cfg.Codex != "" {
		bridge, err := filepath.EvalSymlinks(cfg.Bridge)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, "--ro-bind", bridge, bridge)
	}
	checks, err := identities(files, points...)
	if err != nil {
		return nil, err
	}
	b := box{home: cfg.Home, etc: agentEtc, mounts: mounts, net: true, checks: checks, env: [][2]string{{"HOME", cfg.Home},
		{"PATH", path}, {"TMPDIR", "/tmp"}, {"LANG", "C.UTF-8"},
		{"XDG_CACHE_HOME", "/tmp/cache"}}}
	if cfg.Codex != "" {
		b.env = append(b.env, [2]string{"CODEX_HOME", codexHome})
	}
	cmd := exec.CommandContext(ctx, l.bwrap, b.args(folder, append([]string{run}, args...))...)
	cmd.Env = []string{}
	cmd.ExtraFiles = files
	return cmd, nil
}

// CodexProgram returns the entry point and the read-only path containing its native executable.
func CodexProgram(program string) (string, string, error) {
	prog, err := filepath.EvalSymlinks(program)
	if err != nil {
		return "", "", err
	}
	if filepath.Ext(prog) == ".js" {
		pkg := filepath.Dir(filepath.Dir(prog))
		if !strings.HasSuffix(prog, "/node_modules/@openai/codex/bin/codex.js") {
			return "", "", refuse(prog, "expected the Codex npm launcher or a native Codex binary")
		}
		return prog, pkg, nil
	}
	return prog, prog, nil
}

// agentSessions hashes the full folder path because Claude's folder encoding can give distinct projects the same name.
func agentSessions(sessionRoot string, projects *os.File, folder string) (*os.File, error) {
	if sessionRoot == "" {
		return openChild(projects, SessionDir(folder), true, true)
	}
	if err := os.MkdirAll(sessionRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create Claude session storage: %w", err)
	}
	root, err := openDir(sessionRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(folder)))
	return openChild(root, key, true, true)
}

// MountSources are the host paths that cmd, from AgentCommand, mounts in its sandbox, read from its bubblewrap
// arguments, so they are always the mounts the sandbox gets.
func MountSources(cmd *exec.Cmd) []string {
	var out []string
	for i := 1; i+2 < len(cmd.Args) && cmd.Args[i] != "--"; i++ {
		switch cmd.Args[i] {
		case "--bind", "--ro-bind", "--ro-bind-try", "--dev-bind":
			src := cmd.Args[i+1]
			if n, ok := strings.CutPrefix(src, "/proc/self/fd/"); ok {
				k, _ := strconv.Atoi(n) // the descriptor bubblewrap gets; this process's own gives the path
				src, _ = os.Readlink("/proc/self/fd/" + strconv.Itoa(int(cmd.ExtraFiles[k-3].Fd())))
			}
			if src != "" {
				out = append(out, src)
			}
			i += 2
		}
	}
	return out
}

// Outside returns a *RefusedError when the state directory dir and a mount source are the same directory or one holds
// the other, by any of three rules: the real paths, after symlinks, where one holds the other; dev:ino, where dir or a
// folder above it is the source under another path; and /proc/self/mountinfo, where both are on one filesystem and
// one's path inside it holds the other's, which catches a bind mount of a folder inside a source. A dir that does not
// exist yet is resolved through its deepest existing parent.
func Outside(dir string, sources []string) error {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return refuse(dir, err.Error())
	}
	var mounts [][3]string // device, root inside the filesystem, mount point
	esc := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 4 {
			mounts = append(mounts, [3]string{f[2], esc.Replace(f[3]), esc.Replace(f[4])})
		}
	}
	within := func(p, root string) bool { return p == root || root == "/" || strings.HasPrefix(p, root+"/") }
	real := func(p string) (string, error) {
		p, rest := filepath.Clean(p), ""
		for _, err := os.Lstat(p); err != nil && p != "/"; _, err = os.Lstat(p) {
			rest, p = filepath.Join(filepath.Base(p), rest), filepath.Dir(p)
		}
		p, err := filepath.EvalSymlinks(p)
		return filepath.Join(p, rest), err
	}
	place := func(p string) (string, string) { // the last mount on the longest mount point is the one on top
		var m [3]string
		for _, n := range mounts {
			if within(p, n[2]) && len(n[2]) >= len(m[2]) {
				m = n
			}
		}
		return m[0], filepath.Join(m[1], strings.TrimPrefix(p, m[2]))
	}
	rdir, err := real(dir)
	if err != nil {
		return refuse(dir, err.Error())
	}
	dev, path := place(rdir)
	for _, src := range sources {
		rsrc, err := real(src)
		if err != nil {
			return refuse(dir, err.Error())
		}
		sdev, spath := place(rsrc)
		s, serr := os.Stat(rsrc)
		alias := false
		for p := rdir; serr == nil && !alias && p != "/"; p = filepath.Dir(p) {
			a, err := os.Stat(p)
			alias = err == nil && os.SameFile(a, s)
		}
		for _, r := range []struct {
			hit bool
			why string
		}{{rdir == rsrc, "it is "}, {within(rdir, rsrc), "it is inside "}, {within(rsrc, rdir), "it holds "},
			{alias, "it or a folder above it is, under another path, "},
			{dev == sdev && (within(path, spath) || within(spath, path)), "through a bind mount, it is, holds or is in "},
		} {
			if r.hit {
				return refuse(dir, r.why+src+", and Claude's sandbox shows "+src)
			}
		}
	}
	return nil
}
