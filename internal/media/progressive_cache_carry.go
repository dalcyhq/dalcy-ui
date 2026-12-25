package media

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
)

// progressiveCacheKeysWait bounds the dalcy run that lists the keys of the saved segments.
const progressiveCacheKeysWait = 15 * time.Second

// carryProgressiveCache moves the saved segments of an earlier revision to the project as it is now, and drops those the
// edit changed, keeping those aside for a later revision. dalcy's key of a draft covers the FFmpeg version, the arguments, the filter graph and the stamps of the
// files it reads, so a segment is what a render would write now if its key is the same and the bytes of every file it
// read but the project file are too. It returns nil when it cannot tell, or when no segment has a key.
func (a *App) carryProgressiveCache(ctx context.Context, m progressiveCacheManifest,
	settings progressiveCacheSettings) *progressiveCacheManifest {
	if m.Settings.Version != settings.Version || m.Settings.Runner != settings.Runner || m.Inputs == "" {
		return nil
	}
	old := m.Readset.record()
	links, err := linkTableContext(ctx, a.folder, old.skip)
	if err != nil {
		return nil
	}
	old.links = links
	if inputs, err := a.progressiveCacheInputs(ctx, old); err != nil || inputs != m.Inputs {
		return nil
	}
	saved := slices.DeleteFunc(m.files(), func(s progressiveCacheSegment) bool { return s.Key == "" })
	if len(saved) == 0 {
		return nil
	}
	keys, err := a.draftKeys(ctx, slices.DeleteFunc(slices.Clone(saved), func(s progressiveCacheSegment) bool {
		return s.To > settings.Frames
	}))
	if err != nil {
		return nil
	}
	m.Segments, m.Parked = nil, nil
	taken := map[string]bool{}
	for _, s := range saved {
		// One segment for each place: two of one range with one key render the same.
		place := fmt.Sprintf("%s:%d:%d", s.Mode, s.From, s.To)
		now := keys[[2]int{s.From, s.To}]
		if s.To <= settings.Frames && (now == s.Key || slices.Contains(s.Also, now)) && !taken[place] {
			taken[place] = true
			if now != s.Key {
				was := s
				s.Key, s.Also = now, slices.DeleteFunc(slices.Clone(s.Also), func(k string) bool { return k == now })
				s.knownAs(was)
			}
			m.Segments = append(m.Segments, s)
		} else {
			m.park(s)
		}
	}
	slices.SortStableFunc(m.Segments, func(a, b progressiveCacheSegment) int { return a.From - b.From })
	if old.digest, err = digestContext(ctx, a.folder, old.files, links, &a.hashes); err != nil {
		return nil
	}
	m.Settings, m.Readset = settings, cachedReadset(old)
	// A file replaced while dalcy listed the keys is in the new digest, so the files are compared with those of the saved
	// segments again after it was taken.
	if inputs, err := a.progressiveCacheInputs(ctx, old); err != nil || inputs != m.Inputs {
		return nil
	}
	if !old.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) {
		return nil
	}
	if err := a.writeProgressiveCacheManifest(ctx, m); err != nil {
		return nil
	}
	if err := a.removeProgressiveCacheOrphans(ctx, m); err != nil {
		return nil
	}
	return &m
}

// progressiveCacheInputs is the digest of a read set without the project file.
func (a *App) progressiveCacheInputs(ctx context.Context, r record) (string, error) {
	files := slices.DeleteFunc(slices.Clone(r.files), func(p string) bool { return p == projectFile })
	return digestContext(ctx, a.folder, files, r.links, &a.hashes)
}

// draftKeys asks dalcy for the key that a draft render of each segment would have now.
func (a *App) draftKeys(ctx context.Context, segments []progressiveCacheSegment) (map[[2]int]string, error) {
	ctx, cancel := context.WithTimeout(ctx, progressiveCacheKeysWait)
	defer cancel()
	if len(segments) == 0 {
		return map[[2]int]string{}, nil
	}
	var ranges []string
	for _, s := range segments {
		ranges = append(ranges, fmt.Sprintf("%df-%df", s.From, s.To))
	}
	slices.Sort(ranges)
	ranges = slices.Compact(ranges)
	res, err := a.run.Run(ctx, sandbox.DalcyRead, a.folder, "graph", "--draft-ranges", strings.Join(ranges, ","), "--json")
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("dalcy graph failed: %s", diagnostic(res))
	}
	var out struct {
		Drafts []struct {
			From int    `json:"from"`
			To   int    `json:"to"`
			Key  string `json:"key"`
		} `json:"drafts"`
	}
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return nil, fmt.Errorf("dalcy graph printed an unexpected result: %w", err)
	}
	keys := make(map[[2]int]string, len(out.Drafts))
	for _, d := range out.Drafts {
		keys[[2]int{d.From, d.To}] = d.Key
	}
	return keys, nil
}
