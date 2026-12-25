// Command dalcy-ui opens a folder of media in the browser and edits it with dalcy.
//
//	dalcy-ui [--demo] [--no-open] [--listen ip:port] [--allow-host name]... [--tailscale-user login]... [--youtube-client file] <folder>
//
// `dalcy-ui mcp` is the MCP bridge that Claude starts inside its sandbox; it is not for people to run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/dalcyhq/dalcy-ui/internal/agent"
	"github.com/dalcyhq/dalcy-ui/internal/mcpbridge"
	"github.com/dalcyhq/dalcy-ui/internal/media"
	"github.com/dalcyhq/dalcy-ui/internal/preflight"
	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
	"github.com/dalcyhq/dalcy-ui/internal/web"
	"github.com/dalcyhq/dalcy-ui/internal/youtube"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "mcp" {
		err := mcpbridge.Serve(context.Background(), os.Stdin, os.Stdout, os.Getenv("DALCY_UI_ADDR"),
			os.Getenv("DALCY_UI_TOKEN"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "dalcy-ui mcp:", err)
			os.Exit(1)
		}
		return
	}
	noOpen := flag.Bool("no-open", false, "print the URL and do not open a browser")
	demo := flag.Bool("demo", false, "treat the startup project as a demo")
	provider := flag.String("agent", "claude", "chat agent: claude or codex")
	models := flag.String("whisper-models", "", "directory containing whisper models for tightening")
	detectModel := flag.String("detect-model", "", "local OpenVINO IR XML model for object detection")
	detectFormat := flag.String("detect-format", "coco6", "OpenVINO detection output format: coco6 or ssd7")
	detectClasses := flag.String("detect-classes", "person:0", "detector classes as name:id pairs, for example person:0,car:2")
	detectRuntime := flag.String("detect-runtime", "", "Python virtual environment containing detector packages")
	detectPersonModel := flag.String("detect-person-model", "", "OpenVINO IR XML model for person detection (coco6 or ssd7; class person:0 by default)")
	detectPersonFormat := flag.String("detect-person-format", "coco6", "person detector output format: coco6 or ssd7")
	detectPersonClasses := flag.String("detect-person-classes", "person:0", "person model labels and IDs")
	detectFaceModel := flag.String("detect-face-model", "", "OpenVINO IR XML model for face detection")
	detectFaceFormat := flag.String("detect-face-format", "coco6", "face detector output format: coco6 or ssd7")
	detectFaceClasses := flag.String("detect-face-classes", "face:0", "face model labels and IDs")
	var listen server.Listen
	flag.StringVar(&listen.Addr, "listen", server.DefaultAddr, "listen on `ip:port`")
	addHost := func(s string) error { listen.AllowHosts = append(listen.AllowHosts, s); return nil }
	flag.Func("allow-host", "accept this `name` in the Host and Origin headers; repeatable", addHost)
	addUser := func(s string) error {
		if s == "" {
			return errors.New("want a login such as alice@example.com")
		}
		listen.TailscaleUsers = append(listen.TailscaleUsers, s)
		return nil
	}
	flag.Func("tailscale-user", "sign in this Tailscale `login` from tailscale serve without the token; repeatable", addUser)
	youtubeClient := flag.String("youtube-client", "", "sign in to YouTube with the Web client in this JSON `file`")
	const usage = "usage: dalcy-ui [--demo] [--no-open] [--listen ip:port] [--allow-host name]... [--tailscale-user login]... " +
		"[--youtube-client file] [--agent claude|codex] [--whisper-models dir] [--detect-model model.xml] " +
		"[--detect-format coco6|ssd7] [--detect-classes name:id,...] [--detect-person-model model.xml] " +
		"[--detect-face-model model.xml] [--detect-runtime dir] <folder>"
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() != 1 || (*provider != "claude" && *provider != "codex") {
		flag.Usage()
		os.Exit(2)
	}
	if err := listen.Check(); err != nil {
		fmt.Fprintln(os.Stderr, "dalcy-ui:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, flag.Arg(0), !*noOpen, listen, *youtubeClient, *provider, *demo, *models, *detectModel,
		*detectFormat, *detectClasses, *detectRuntime, *detectPersonModel, *detectPersonFormat, *detectPersonClasses,
		*detectFaceModel, *detectFaceFormat, *detectFaceClasses); err != nil {
		fmt.Fprintln(os.Stderr, "dalcy-ui:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, arg string, open bool, listen server.Listen, youtubeClient, provider string, demo bool,
	models, detectModel, detectFormat, detectClasses, detectRuntime, detectPersonModel, detectPersonFormat,
	detectPersonClasses, detectFaceModel, detectFaceFormat, detectFaceClasses string) error {
	tools, problems, warnings := preflight.Find(ctx)
	if provider == "claude" {
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, "dalcy-ui: warning:", w)
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "dalcy-ui: missing:", p)
		}
		return errors.New("cannot start until the programs above are installed")
	}
	folder, err := folderPath(arg)
	if err != nil {
		return err
	}
	if models != "" {
		models, err = folderPath(models)
		if err != nil {
			return err
		}
	}
	for _, model := range []*string{&detectModel, &detectPersonModel, &detectFaceModel} {
		if *model == "" {
			continue
		}
		*model, err = folderPath(*model)
		if err != nil {
			return err
		}
	}
	if detectRuntime != "" {
		detectRuntime, err = folderPath(detectRuntime)
		if err != nil {
			return err
		}
	}
	launcher, err := sandbox.New(sandbox.Config{Bwrap: tools.Bwrap, Dalcy: tools.Dalcy, FFmpeg: tools.FFmpeg,
		WhisperModels: models, DetectorModel: detectModel, DetectorFormat: detectFormat, DetectorClasses: detectClasses,
		DetectorRuntime: detectRuntime, PersonModel: detectPersonModel, PersonFormat: detectPersonFormat,
		PersonClasses: detectPersonClasses, FaceModel: detectFaceModel, FaceFormat: detectFaceFormat,
		FaceClasses: detectFaceClasses})
	if err != nil {
		return err
	}
	if err := launcher.CheckFFmpeg(ctx); err != nil {
		return err
	}
	preferred := "Claude"
	if provider == "codex" {
		preferred = "Codex"
	}
	build := func(folder string) (server.ProjectApp, error) {
		return projectApp(ctx, folder, launcher, listen, youtubeClient, preferred)
	}
	ctrl, err := server.NewProjects(folder, build).WithListen(listen).WithDemo(demo).Run(ctx)
	if err != nil {
		return err
	}
	fmt.Println("dalcy-ui: open", ctrl.LaunchURL())
	if open {
		openBrowser(ctrl.LaunchURL())
	}
	if err := ctrl.Wait(); !errors.Is(err, server.ErrServerClosed) {
		return err
	}
	return nil
}

func projectApp(ctx context.Context, folder string, launcher *sandbox.Launcher, listen server.Listen,
	youtubeClient, provider string) (server.ProjectApp, error) {
	if err := sandbox.CheckFolder(folder); err != nil {
		return server.ProjectApp{}, err
	}
	pages := media.New(folder, launcher, web.Files)
	drawer, err := chat(ctx, folder, launcher, pages, provider)
	if err != nil {
		return server.ProjectApp{}, err
	}
	type work interface {
		Busy() bool
		Wait()
	}
	workers := []work{pages, drawer}
	var app server.App = drawer
	if youtubeClient != "" {
		yt, err := signIn(youtubeClient, app, pages, listen)
		if err != nil {
			return server.ProjectApp{}, err
		}
		app, workers = yt, append(workers, yt)
	}
	busy := func() bool {
		return slices.ContainsFunc(workers, work.Busy)
	}
	wait := func() {
		for _, worker := range workers {
			worker.Wait()
		}
	}
	return server.ProjectApp{App: app, Busy: busy, Wait: wait, Current: pages.Current}, nil
}

// chat puts the drawer's chat routes and selected agent in front of next. The conversation is saved
// under $XDG_STATE_HOME/dalcy-ui (~/.local/state/dalcy-ui by default), outside the folder.
func chat(ctx context.Context, folder string, launcher *sandbox.Launcher, next *media.App, provider string) (*agent.App, error) {
	home, herr := os.UserHomeDir()
	self, serr := os.Executable()
	if err := errors.Join(herr, serr); err != nil {
		return nil, err
	}
	state := stateDir(home)
	cfg := agent.Config{Folder: folder, StateDir: state, Default: provider,
		Unavailable: make(map[string]string), Sandbox: sandbox.AgentConfig{Home: home, Bridge: self,
			SessionRoot: state + "-claude", CodexState: state + "-codex"},
		DetectorClasses: launcher.DetectorClasses(), DetectorConfigured: launcher.DetectorConfigured()}
	cfg.Sandbox.Claude, _ = exec.LookPath("claude")
	cfg.Sandbox.Codex, _ = exec.LookPath("codex")
	claude, codex := cfg.Sandbox, cfg.Sandbox
	claude.Codex = ""
	for _, candidate := range []struct {
		name string
		cfg  sandbox.AgentConfig
	}{{"Claude", claude}, {"Codex", codex}} {
		if why := agentAvailability(ctx, launcher, folder, candidate.name, candidate.cfg); why != "" {
			cfg.Unavailable[candidate.name] = why
		}
	}
	if len(cfg.Unavailable) < 2 {
		guide, err := launcher.Run(ctx, sandbox.DalcyRead, folder, "guide", "project")
		if err != nil {
			return nil, fmt.Errorf("read dalcy project guide: %w", err)
		}
		if guide.ExitCode != 0 {
			return nil, fmt.Errorf("read dalcy project guide: %s", strings.TrimSpace(string(guide.Stderr)))
		}
		cfg.Guide = string(guide.Stdout)
	}
	return agent.New(cfg, launcher, next), nil
}

// stateDir is $XDG_STATE_HOME/dalcy-ui, or ~/.local/state/dalcy-ui.
func stateDir(home string) string {
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "dalcy-ui")
}

// signIn puts the YouTube sign-in in front of next; Google's redirect must reach dalcy-ui through tailscale serve.
func signIn(client string, next server.App, pages *media.App, listen server.Listen) (*youtube.App, error) {
	home, herr := os.UserHomeDir()
	g, _ := next.(youtube.Guard) // Claude's sandbox must not reach the token
	yt, err := youtube.New(youtube.Config{ClientFile: client, StateDir: stateDir(home), Guard: g, Pages: pages}, next)
	if err = errors.Join(herr, err); err == nil &&
		(!slices.Contains(listen.AllowHosts, yt.RedirectHost()) || len(listen.TailscaleUsers) == 0) {
		err = fmt.Errorf("--youtube-client: the redirect URI's host %s needs --allow-host %[1]s and --tailscale-user",
			yt.RedirectHost())
	}
	return yt, err
}

// folderPath makes arg absolute without cleaning it, so the sandbox still sees and refuses a "." or ".." part. A bare
// "." or a leading "./" names the working directory.
func folderPath(arg string) (string, error) {
	wd, err := os.Getwd()
	if err != nil || arg == "." {
		return wd, err
	}
	if filepath.IsAbs(arg) {
		return strings.TrimSuffix(arg, "/"), nil
	}
	return wd + "/" + strings.TrimSuffix(strings.TrimPrefix(arg, "./"), "/"), nil
}

// openBrowser starts $BROWSER, wslview (WSL) or xdg-open with the URL, the first that exists.
func openBrowser(url string) {
	for _, prog := range []string{os.Getenv("BROWSER"), "wslview", "xdg-open"} {
		if p, err := exec.LookPath(prog); err == nil && exec.Command(p, url).Start() == nil {
			return
		}
	}
	fmt.Fprintln(os.Stderr, "dalcy-ui: no browser found; open the URL above")
}
