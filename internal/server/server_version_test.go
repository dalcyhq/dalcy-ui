package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

type versionHeaderApp struct{}

func (versionHeaderApp) StartSession(*Session) {}

func (versionHeaderApp) ServeSession(w http.ResponseWriter, _ *http.Request, _ *Session) {
	w.WriteHeader(http.StatusNoContent)
}

func TestProjectVersionHeaderOnFixedServer(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	ss := newSession(t.Context(), root)
	ssID := "session-id"
	in := &instance{app: versionHeaderApp{}, root: root, hosts: map[string]struct{}{"127.0.0.1:8000": {}},
		cookie: "dalcy_s_8000", version: "fixed-project-version", sessions: map[string]*Session{ssID: ss}}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8000/api/progressive-cache", nil)
	req.AddCookie(&http.Cookie{Name: in.cookie, Value: ssID})
	req.Header.Set("X-Dalcy-Project", "old-project-version")
	res := httptest.NewRecorder()
	in.ServeHTTP(res, req)

	require.Equal(t, http.StatusNoContent, res.Code)
	require.Equal(t, "fixed-project-version", res.Header().Get("X-Dalcy-Project"))
	require.Equal(t, "fixed", res.Header().Get("X-Dalcy-Project-Mode"))

	in.build = func(string) (ProjectApp, error) { return ProjectApp{App: versionHeaderApp{}}, nil }
	req.Header.Set("X-Dalcy-Project", "fixed-project-version")
	res = httptest.NewRecorder()
	in.ServeHTTP(res, req)

	require.Equal(t, http.StatusNoContent, res.Code)
	require.Equal(t, "managed", res.Header().Get("X-Dalcy-Project-Mode"))
}
