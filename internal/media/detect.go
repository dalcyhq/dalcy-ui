package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

const maxDetectionSamples = 300
const objectDetectionTimeout = 10 * time.Minute
const maxDetectionResponse = 900 << 10

// matteEvery is the spacing, in seconds, of the frames dalcy reads for a matte. It is shorter than the shortest sample
// spacing, so a face that moves or is missed between two samples stays covered.
const matteEvery = "0.1"

// These rules leave weak boxes on water, hands and foliage out of the matte. dalcy draws a track when one of its boxes
// reaches matteTrackPeak or three reach matteTrackSupport, and draws its boxes only near one that reaches the support
// or in a short weak stretch between two such parts.
// A short or weak detection of a real face can stay uncovered. The README says how to make a matte without them.
const (
	matteTrackPeak    = "0.8"
	matteTrackSupport = "0.5"
)

type detectorRunner interface {
	RunDetect(context.Context, string, ...string) (sandbox.Result, error)
}

// DetectObjects samples a local media file and reports stretches where the configured classes were not detected.
// It never makes or applies an edit plan.
func (a *App) DetectObjects(ctx context.Context, s *server.Session, revision, file, classes string, from, to, every,
	minDuration, confidence float64, matte bool, mattePadding float64) ([]byte, error) {
	if revision == "" || a.Revision(s) != revision {
		return nil, errors.New("the project changed; get_selection gives the new revision")
	}
	if !validDetectionRange(from, to, every, minDuration) {
		return nil, errors.New("object detection needs a valid source-time range, sample spacing from 0.2 to 60 seconds, and no more than 300 samples")
	}
	if math.IsNaN(confidence) || math.IsInf(confidence, 0) || confidence < 0 || confidence > 1 {
		return nil, errors.New("detector confidence must be from 0 to 1")
	}
	if classes != "" && !validDetectionClasses(classes) {
		return nil, errors.New("detector classes must use unique name:id pairs, for example person:0,car:2")
	}
	if matte && (math.IsNaN(mattePadding) || math.IsInf(mattePadding, 0) || mattePadding < 0 || mattePadding > 1) {
		return nil, errors.New("matte padding must be between 0 and 1")
	}
	path, err := detectionFile(a.folder, file)
	if err != nil {
		return nil, err
	}
	run, ok := a.run.(detectorRunner)
	if !ok {
		return nil, errors.New("object detection is unavailable; configure dalcy-ui with --detect-model model.xml")
	}
	if matte {
		from = a.matteFrom(ctx, s, file, from)
	}
	args := []string{"--from", strconv.FormatFloat(from, 'f', -1, 64), "--to", strconv.FormatFloat(to, 'f', -1, 64),
		"--every", strconv.FormatFloat(every, 'f', -1, 64), "--min", strconv.FormatFloat(minDuration, 'f', -1, 64),
		"--confidence", strconv.FormatFloat(confidence, 'f', -1, 64)}
	if classes != "" {
		args = append(args, "--classes", classes)
	}
	if matte {
		var nonce [12]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, fmt.Errorf("make a unique matte name: %w", err)
		}
		args = append(args, "--matte-out", "analysis/face-matte-"+hex.EncodeToString(nonce[:])+".mkv",
			"--matte-padding", fmt.Sprintf("%.3f", mattePadding), "--matte-every", matteEvery,
			"--matte-track-peak", matteTrackPeak, "--matte-track-support", matteTrackSupport)
	}
	args = append(args, "--json", path)
	res, err := func() (sandbox.Result, error) {
		leave, err := a.enter(ctx, nil)
		if err != nil {
			return sandbox.Result{}, err
		}
		defer leave()
		if err := ctx.Err(); err != nil {
			return sandbox.Result{}, err
		}
		if a.Revision(s) != revision {
			return sandbox.Result{}, errors.New("the project changed while waiting to detect objects")
		}
		detectCtx, cancel := context.WithTimeout(ctx, objectDetectionTimeout)
		defer cancel()
		return run.RunDetect(detectCtx, a.folder, args...)
	}()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var class *sandbox.DetectorClassError
		if strings.Contains(err.Error(), "not configured") || errors.As(err, &class) {
			return nil, err
		}
		return nil, errors.New("object detection could not run in the local sandbox; check detector dependencies and file access")
	}
	if res.ExitCode != 0 {
		detail := strings.ToLower(string(res.Stderr) + "\n" + string(res.Stdout))
		if strings.Contains(detail, "executable file not found") {
			return nil, errors.New("object detection could not find Python 3; install it or configure --detect-runtime")
		}
		if strings.Contains(detail, "no module named") || strings.Contains(detail, "modulenotfounderror") {
			return nil, errors.New("object detection needs OpenVINO, OpenCV and NumPy in the local Python 3 environment")
		}
		if matte && strings.Contains(detail, "flag provided but not defined: -matte-") {
			return nil, errors.New("the installed dalcy is too old to make a face matte: its detect command lacks --matte-every, --matte-track-peak or --matte-track-support. Install a newer dalcy; the dalcy-ui README names the version")
		}
		return nil, errors.New(strings.ReplaceAll(diagnostic(res), path, filepath.ToSlash(file)))
	}
	if a.Revision(s) != revision {
		return nil, errors.New("the project changed while detecting objects; run detection again")
	}
	var report map[string]any
	if json.Unmarshal(res.Stdout, &report) != nil || report["suggested_empty_ranges"] == nil {
		return nil, errors.New("dalcy detect returned an unexpected result")
	}
	// The command receives an absolute path for sandbox file access. Keep the model's result project-relative.
	report["file"] = filepath.ToSlash(file)
	if matteFile, ok := report["matte_file"].(string); ok {
		report["matte_file"] = filepath.ToSlash(filepath.Join(".dalcy", "ui", matteFile))
		report["matte_warning"] = matteWarning(report)
	}
	report["review_required"] = true
	report["warning"] = "These ranges had no selected-class detections at sampled timestamps. Objects may appear between samples or be missed by the model. Review any proposed edit plan before applying it. Only the user can apply a plan."
	b, err := json.Marshal(report)
	if err != nil {
		return nil, fmt.Errorf("object detection result: %w", err)
	}
	if len(b) > maxDetectionResponse {
		return nil, errors.New("object detection returned too much detail; increase the sample spacing and try again")
	}
	return b, nil
}

// matteFrom moves a detection for a clip with a changed speed back to the start of the source frame that is shown at from,
// so the matte and the picture change frames together. It keeps from when a clip of the source plays at normal speed or
// starts in between, or when the source does not show each frame for the same number of program frames.
func (a *App) matteFrom(ctx context.Context, s *server.Session, file string, from float64) float64 {
	a.mu.Lock()
	p := a.projects[s]
	a.mu.Unlock()
	var timeline videoTimeline
	if json.Unmarshal(p.Check, &timeline) != nil || timeline.FPS <= 0 {
		return from
	}
	file = filepath.ToSlash(filepath.Clean(file))
	frame := int(math.Round(from * float64(timeline.FPS)))
	shown := framesShown(a.videoRate(ctx, file), timeline.FPS)
	if shown < 2 || math.Abs(from*float64(timeline.FPS)-float64(frame)) > 1e-6 {
		return from
	}
	start, retimed := frame-frame%shown, false
	for _, clip := range timeline.Clips {
		if clip.Kind != "media" || filepath.ToSlash(filepath.Clean(p.Media[clip.Media].File)) != file {
			continue
		}
		speed, constant := clip.rate()
		if constant && speed.P == speed.Q || clip.In > start && clip.In <= frame {
			return from
		}
		retimed = retimed || constant
	}
	if !retimed {
		return from
	}
	return float64(start) / float64(timeline.FPS)
}

// matteWarning names the spacing dalcy used, which is wider than the requested one for a long range.
func matteWarning(report map[string]any) string {
	spacing := "between the listed samples"
	if coverage, ok := report["matte_coverage"].(map[string]any); ok {
		if sampling, ok := coverage["sampling"].(map[string]any); ok {
			if every, ok := sampling["every_s"].(float64); ok {
				spacing = fmt.Sprintf("every %.3g seconds", every)
			}
		}
	}
	return "The matte uses padded detector rectangles, not object silhouettes. It follows frames read " + spacing +
		", not only the listed samples, and carries a track over a few missed frames. It draws a track only when one of its boxes scores " + matteTrackPeak +
		" or three score " + matteTrackSupport + ", so a short or weak detection of a real face can stay uncovered. Longer uncovered intervals stay black. Review the preview before applying a mosaic plan."
}

func validDetectionClasses(value string) bool {
	if len(value) > 2048 {
		return false
	}
	seenNames, seenIDs := map[string]bool{}, map[int]bool{}
	items := strings.Split(value, ",")
	if len(items) == 0 || len(items) > 80 {
		return false
	}
	for _, item := range items {
		name, idText, ok := strings.Cut(strings.TrimSpace(item), ":")
		if !ok || strings.TrimSpace(name) == "" || len(name) > 80 {
			return false
		}
		id, err := strconv.Atoi(strings.TrimSpace(idText))
		if err != nil || id < 0 || id > 1_000_000 {
			return false
		}
		name = strings.TrimSpace(name)
		if seenNames[name] || seenIDs[id] {
			return false
		}
		seenNames[name], seenIDs[id] = true, true
	}
	return true
}

func validDetectionRange(from, to, every, minDuration float64) bool {
	for _, v := range []float64{from, to, every, minDuration} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	if from < 0 || to <= from || every < 0.2 || every > 60 || minDuration < 0 {
		return false
	}
	return math.Ceil((to-from)/every)+1 <= maxDetectionSamples
}

func detectionFile(folder, name string) (string, error) {
	if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name || !filepath.IsLocal(name) || strings.Contains(name, `\`) {
		return "", errors.New("object detection needs a project-relative media path without . or .. segments")
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return "", err
	}
	f, err := root.Open(name)
	_ = root.Close()
	if err != nil {
		return "", fmt.Errorf("object detection cannot read %s: %w", name, err)
	}
	info, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("object detection path must name a regular media file")
	}
	return filepath.Join(folder, name), nil
}
