package youtube

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// Upload is the last upload as the page shows it.
type Upload struct {
	State string `json:"state"` // uploading, done or failed
	Name  string `json:"name"`
	Sent  int64  `json:"sent"`
	Total int64  `json:"total"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

type meta struct {
	Title         string `json:"title"`
	Description   string `json:"description"`
	Privacy       string `json:"privacy"`
	MadeForKids   bool   `json:"made_for_kids"`
	PaidPlacement bool   `json:"paid_placement"`
	Token         int64  `json:"token"` // the page's, see Pages
}

// check applies YouTube's limits on the fields.
func (m meta) check() error {
	switch {
	case m.Title == "" || utf8.RuneCountInString(m.Title) > 100:
		return errors.New("the title takes 1 to 100 characters")
	case utf8.RuneCountInString(m.Description) > 5000:
		return errors.New("the description takes at most 5000 characters")
	case strings.ContainsAny(m.Title+m.Description, "<>"):
		return errors.New("the title and description cannot hold < or >")
	case m.Privacy != "private" && m.Privacy != "unlisted" && m.Privacy != "public":
		return errors.New("privacy is private, unlisted or public")
	}
	return nil
}

// uploadPost starts uploading the session's newest final render, one upload at a time.
func (a *App) uploadPost(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var m meta
	err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&m)
	if err == nil {
		err = m.check()
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !a.pages.Current(w, s, m.Token) {
		return
	}
	f, name, ferr := a.pages.OpenFinal(s)
	a.mu.Lock()
	defer a.mu.Unlock()
	// dalcy-ui has one owner and one YouTube channel.
	tok, terr := a.load()
	switch {
	case terr != nil:
		http.Error(w, "sign in to YouTube first", http.StatusConflict)
	case ferr != nil:
		http.Error(w, "dalcy-ui cannot open the render: "+ferr.Error(), http.StatusConflict)
	case f == nil:
		http.Error(w, "render the video first", http.StatusConflict)
	case a.up != nil && a.up.State == "uploading":
		http.Error(w, "an upload is running", http.StatusConflict)
	default:
		a.up = &Upload{State: "uploading", Name: name}
		a.sent.Store(0)
		a.work.Go(func() { a.upload(s.Context(), f, m, tok) })
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if f != nil {
		_ = f.Close()
	}
}

// upload sends f, which it closes.
func (a *App) upload(ctx context.Context, f *os.File, m meta, tok *oauth2.Token) {
	defer func() { _ = f.Close() }()
	var id string
	fi, err := f.Stat()
	if err == nil {
		a.mu.Lock()
		a.up.Total = fi.Size()
		a.mu.Unlock()
		id, err = a.send(ctx, a.conf.Client(ctx, tok), f, fi.Size(), m)
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.ErrorCode == "invalid_grant" {
			a.forgetRefused(tok)
		}
		err = fmt.Errorf("sign in to YouTube again (%s)", re.ErrorCode)
	} else if errors.Is(err, errTokenRefused) {
		a.forgetRefused(tok)
		err = errors.New("sign in to YouTube again (token refused)")
	}
	a.mu.Lock()
	a.up.State, a.up.URL = "done", "https://www.youtube.com/watch?v="+id
	if err != nil {
		a.up.State, a.up.URL, a.up.Error = "failed", "", err.Error()
	}
	a.mu.Unlock()
}

// An upload sends chunks of 8 MiB, a multiple of YouTube's 256 KiB, and gives up after retries failed requests in a
// row without progress.
const (
	chunk      = 8 << 20
	retries    = 5
	retryDelay = 3 * time.Second
)

// send starts a resumable upload session and sends the file in chunks, resuming from what YouTube has after an error.
func (a *App) send(ctx context.Context, c *http.Client, f *os.File, size int64, m meta) (string, error) {
	status := map[string]any{"privacyStatus": m.Privacy, "selfDeclaredMadeForKids": m.MadeForKids}
	body, _ := json.Marshal(map[string]any{ // maps of strings and booleans always marshal
		"snippet": map[string]string{"title": m.Title, "description": m.Description}, "status": status,
		"paidProductPlacementDetails": map[string]bool{"hasPaidProductPlacement": m.PaidPlacement}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, a.api+"/upload/youtube/v3/videos?uploadType=resumable"+
		"&part=snippet,status,paidProductPlacementDetails", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", "video/mp4")
	req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	session := resp.Header.Get("Location")
	if err := refused(resp); err != nil || session == "" {
		return "", cmp.Or(err, errors.New("no upload session from YouTube"))
	}
	var off int64
	fails, probe := 0, false
	for {
		var rd io.Reader = http.NoBody
		n, rng := min(chunk, size-off), "bytes */"+strconv.FormatInt(size, 10)
		if !probe {
			a.sent.Store(off)
			rd = &counter{r: io.NewSectionReader(f, off, n), n: &a.sent}
			rng = fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, size)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, session, rd)
		if !probe {
			req.ContentLength = n
			req.Header.Set("Content-Type", "video/mp4") // as the session start declared
		}
		req.Header.Set("Content-Range", rng)
		resp, err := c.Do(req)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case err != nil || resp.StatusCode >= 500: // ask YouTube what it has, after a pause
			if err == nil {
				err = refused(resp)
			}
			if fails++; fails == retries {
				return "", fmt.Errorf("the upload failed %d times: %w", fails, err)
			}
			probe = true
			time.Sleep(retryDelay)
		case resp.StatusCode == http.StatusPermanentRedirect: // YouTube has bytes 0 to the Range end
			next := int64(0)
			if end, err := strconv.ParseInt(strings.TrimPrefix(resp.Header.Get("Range"), "bytes=0-"), 10, 64); err == nil {
				next = end + 1
			}
			_ = resp.Body.Close()
			if next > off { // only failures in a row without progress count
				fails = 0
			} else if !probe { // a part that YouTube kept none of fails; a query after a failure does not count again
				if fails++; fails == retries {
					return "", fmt.Errorf("the upload failed %d times: YouTube kept none of the part", fails)
				}
				time.Sleep(retryDelay)
			}
			off, probe = next, false
		case resp.StatusCode/100 == 2:
			var v struct{ ID string }
			err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v)
			_ = resp.Body.Close()
			if err == nil && v.ID == "" {
				err = errors.New("no video ID from YouTube")
			}
			a.sent.Store(size)
			return v.ID, err
		default:
			return "", refused(resp)
		}
	}
}

var errTokenRefused = errors.New("YouTube refused the token")

// refused closes resp and, unless it is a success, returns YouTube's reason.
func refused(resp *http.Response) error {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return errTokenRefused
	}
	var e struct {
		Error struct {
			Message string
			Errors  []struct{ Reason string }
		}
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
	reason := resp.Status
	if len(e.Error.Errors) > 0 {
		reason = e.Error.Errors[0].Reason
	}
	return fmt.Errorf("refused by YouTube: %s: %s", reason, e.Error.Message)
}

// counter counts the bytes read into n, the upload's progress.
type counter struct {
	r io.Reader
	n *atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n.Add(int64(k))
	return k, err
}
