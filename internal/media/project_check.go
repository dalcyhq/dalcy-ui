package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// checkRoot holds the private copies of the project that dalcy checks.
const checkRoot = ".dalcy/ui/check"

// checkName is the form of a copy's name.
var checkName = regexp.MustCompile(`^check-[A-Z2-7]{26}\.yaml$`)

// staleCopy is the age at which a copy can only be one that a crash left behind.
const staleCopy = 24 * time.Hour

var errCheckTime = errors.New("dalcy check ran out of time")

type checkedProject struct {
	Revision string
	Fps      float64
	Frames   int
	Clips    []struct{ Media string }
}

func (p *checkedProject) decode(res sandbox.Result) bool {
	return res.ExitCode == 0 && json.Unmarshal(res.Stdout, p) == nil && p.Revision != ""
}

// checkAnswer is what dalcy said of a project: the output of a good check, or err.
type checkAnswer struct {
	out    checkedProject
	stdout []byte
	err    string
	late   bool // the check ran out of time
}

// checkCopy has dalcy check data, the project's bytes, as a private copy, so the answer belongs to data whatever
// happens to the project file. The copy lies in the session's folder, which is also the folder dalcy gets. ctx's time
// limit asks the sandbox to stop; checkCopy returns only when no process of the check is left.
func (a *App) checkCopy(ctx context.Context, s *server.Session, data []byte) checkAnswer {
	res, err := a.runCheck(ctx, s, data)
	var answer checkAnswer
	switch {
	case errors.Is(context.Cause(ctx), errCheckTime) && err != nil:
		answer.late, answer.err = true, errCheckTime.Error()
	case err != nil:
		answer.err = err.Error()
	case oldDalcy(res):
		answer.err = "the installed dalcy is too old for this dalcy-ui; run " +
			"go install github.com/dalcyhq/dalcy/cmd/dalcy@main"
	case res.ExitCode != 0:
		answer.err = diagnostic(res)
	case !answer.out.decode(res):
		answer.err = "dalcy check printed an unexpected result"
	case answer.out.Revision != projectRevision(data):
		answer.err = "dalcy check answered for other content than dalcy-ui gave it"
	default:
		answer.stdout = res.Stdout
	}
	return answer
}

func (a *App) runCheck(ctx context.Context, s *server.Session, data []byte) (sandbox.Result, error) {
	folder, err := s.Root().Open(".")
	if err != nil {
		return sandbox.Result{}, err
	}
	defer func() { _ = folder.Close() }()
	dir, err := openDirAt(int(folder.Fd()), checkRoot, true)
	if err != nil {
		return sandbox.Result{}, fmt.Errorf("dalcy-ui cannot open %s: %w", checkRoot, err)
	}
	defer func() { _ = unix.Close(dir) }()
	name := "check-" + rand.Text() + ".yaml"
	f, err := createAt(dir, name)
	if err != nil {
		return sandbox.Result{}, err
	}
	defer func() { _ = unix.Unlinkat(dir, name, 0) }()
	_, err = io.Copy(f, contextReader{ctx: ctx, r: bytes.NewReader(data)})
	if err = errors.Join(err, f.Close()); err != nil {
		return sandbox.Result{}, err
	}
	return a.run.RunInto(ctx, sandbox.DalcyRead, a.folder, ".", folder, "check", "--json", "-p", checkRoot+"/"+name,
		"--dir", ".")
}

// oldDalcy reports whether dalcy refused check's --dir because it does not have the flag.
func oldDalcy(res sandbox.Result) bool {
	var out struct {
		Diagnostics []struct{ Code, Message string }
	}
	return res.ExitCode != 0 && json.Unmarshal(res.Stderr, &out) == nil && len(out.Diagnostics) > 0 &&
		out.Diagnostics[0].Code == "usage" && out.Diagnostics[0].Message == "flag provided but not defined: -dir"
}

// sweepChecks removes the copies that a crash left behind.
func sweepChecks(s *server.Session) {
	folder, err := s.Root().Open(".")
	if err != nil {
		return
	}
	defer func() { _ = folder.Close() }()
	fd, err := openDirAt(int(folder.Fd()), checkRoot, false)
	if err != nil {
		return
	}
	dir := os.NewFile(uintptr(fd), checkRoot)
	defer func() { _ = dir.Close() }()
	names, _ := dir.Readdirnames(-1)
	for _, name := range names {
		var st unix.Stat_t
		if s.Context().Err() != nil {
			return
		}
		if !checkName.MatchString(name) || unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			st.Mode&unix.S_IFMT != unix.S_IFREG || time.Since(time.Unix(st.Mtim.Unix())) < staleCopy {
			continue
		}
		_ = unix.Unlinkat(fd, name, 0)
	}
}

// probeName is the form of the names dalcy gives the entries of its probe cache.
var probeName = regexp.MustCompile(`^(seek-)?[0-9a-f]{32}(\.json)?$`)

// watcherFile reports whether p, relative to the folder, is a file that checks and the project's owner open at any
// time and that never is an input of a preview: a copy being checked, the applied-edits history, or an entry of
// dalcy's probe cache. An entry's name is a hash of what it describes, so a changed input makes a new entry.
func watcherFile(p string) bool {
	if name, ok := strings.CutPrefix(p, checkRoot+"/"); ok {
		return checkName.MatchString(name)
	}
	if name, ok := strings.CutPrefix(p, ".dalcy/probe/"); ok {
		return probeName.MatchString(name)
	}
	return p == appliedFile
}
