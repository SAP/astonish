package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type sessionMatrixFiles struct{ sessionHTTPFiles }

func (s *sessionMatrixFiles) List(context.Context, store.FileStorageBinding, string) (*store.BotFilePage, error) {
	s.calls++
	return &store.BotFilePage{Entries: []store.BotFileEntry{{Path: "result.txt", Kind: store.BotFileRegular, SizeBytes: 2}}}, nil
}
func (s *sessionMatrixFiles) Stat(_ context.Context, _ store.FileStorageBinding, p string) (*store.BotFileEntry, error) {
	s.calls++
	if p != "result.txt" {
		return nil, store.ErrBotNotFound
	}
	return &store.BotFileEntry{Path: p, Kind: store.BotFileRegular, SizeBytes: int64(len(s.content))}, nil
}

// deniedBindingStore models the store-level authorization failure (for
// example a non-member or demoted viewer on a team binding).
type deniedBindingStore struct{ *sessionFilesHTTPStore }

func (deniedBindingStore) GetSessionFileBinding(context.Context, string) (*store.FileStorageBinding, error) {
	return nil, store.ErrBotForbidden
}

// Review item 2: team-scoped session files must not be readable by other team
// members (including viewers) who cannot read the session history.
// Review item 4: authorization failures must be indistinguishable from an
// unknown session ID.
func TestTeamSessionFilesOwnerOnlyMatrix(t *testing.T) {
	id := uuid.NewString()
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceTeam, OwnerID: "eng", ResourceID: id, Generation: uuid.NewString()}
	team := &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b}
	files := &sessionMatrixFiles{sessionHTTPFiles{content: []byte("hi")}}
	svc := &store.Services{Sessions: team, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
	router := mux.NewRouter()
	router.HandleFunc("/api/studio/sessions/{id}/files", StudioSessionFilesHandler)
	router.HandleFunc("/api/studio/sessions/{id}/files/{action:stat|preview|download}", StudioSessionFilesHandler)

	for _, action := range []string{"", "/stat", "/preview", "/download"} {
		for _, tc := range []struct {
			user, team string
			want       int
		}{
			{"owner", "eng", 200},
			{"other-member", "eng", 404},
			{"viewer", "eng", 404},
			{"non-member", "ops", 404},
		} {
			t.Run(tc.user+action, func(t *testing.T) {
				files.calls = 0
				path := "/api/studio/sessions/" + id + "/files" + action + "?path=result.txt"
				r := sessionHTTPPrincipal(t, httptest.NewRequest(http.MethodGet, path, nil), svc, tc.user, tc.team)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				if tc.want == 200 && action == "/preview" {
					// Preview additionally needs the request redactor, which this
					// harness does not wire (503). Authorization is still proven
					// by reaching the file service rather than a denial.
					if w.Code != http.StatusServiceUnavailable || files.calls == 0 {
						t.Fatalf("owner preview: status=%d calls=%d body=%q", w.Code, files.calls, w.Body.String())
					}
					return
				}
				if w.Code != tc.want {
					t.Fatalf("status=%d want %d body=%q", w.Code, tc.want, w.Body.String())
				}
				if tc.want == 200 && action != "" && files.calls == 0 {
					t.Fatal("owner request never reached the file service")
				}
				if tc.want != 200 && files.calls != 0 {
					t.Fatalf("file service consulted for denied caller (%d calls)", files.calls)
				}
			})
		}
	}

	// Status parity: unknown ID and a store-level denial both look missing.
	unknown := sessionHTTPPrincipal(t, httptest.NewRequest(http.MethodGet, "/api/studio/sessions/"+uuid.NewString()+"/files?path=result.txt", nil), svc, "owner", "eng")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, unknown)
	unknownStatus, unknownBody := w.Code, w.Body.String()
	svc.Sessions = deniedBindingStore{team}
	denied := sessionHTTPPrincipal(t, httptest.NewRequest(http.MethodGet, "/api/studio/sessions/"+id+"/files?path=result.txt", nil), svc, "owner", "eng")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, denied)
	if unknownStatus != 404 || w.Code != unknownStatus || w.Body.String() != unknownBody {
		t.Fatalf("existence oracle: unknown=%d %q denied=%d %q", unknownStatus, unknownBody, w.Code, w.Body.String())
	}
	body, _ := io.ReadAll(w.Result().Body)
	if strings.Contains(strings.ToLower(string(body)), "forbidden") {
		t.Fatalf("denial body reveals authorization: %q", body)
	}
}
