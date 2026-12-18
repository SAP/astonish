package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlatformAdminCreateUserNormalisesEmail(t *testing.T) {
	f := newRefreshFixture(t)
	oldBackend, oldSecrets := platformBackendInstance, platformSecretsInstance
	t.Cleanup(func() { platformBackendInstance, platformSecretsInstance = oldBackend, oldSecrets })
	platformBackendInstance = f.db

	create := func(t *testing.T, email string) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"email":%q,"display_name":"Admin Made","password":"long-enough-password"}`, email)
		req := httptest.NewRequest(http.MethodPost, "/api/platform/admin/users", strings.NewReader(body))
		req = req.WithContext(WithPlatformUser(req.Context(), &PlatformUser{PlatformRole: "superadmin"}))
		w := httptest.NewRecorder()
		PlatformAdminCreateUserHandler(w, req)
		return w
	}

	if w := create(t, "  Admin.Made@Example.TEST "); w.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d; body = %s", w.Code, http.StatusCreated, w.Body.String())
	}
	// Login, verification and invites look users up by the lowercased address.
	stored, err := f.db.Users().GetByEmail(context.Background(), "admin.made@example.test")
	if err != nil || stored == nil {
		t.Fatalf("lookup by normalised email = (%v, %v), want the created user", stored, err)
	}

	if w := create(t, "ADMIN.MADE@example.test"); w.Code != http.StatusConflict {
		t.Fatalf("duplicate create status = %d, want %d; body = %s", w.Code, http.StatusConflict, w.Body.String())
	}
}
