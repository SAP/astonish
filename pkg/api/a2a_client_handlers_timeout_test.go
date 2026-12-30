package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateA2ATimeout(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"", true}, {"30s", true}, {"5m", true}, {"300", true},
		{"0", false}, {"-1s", false}, {"five minutes", false},
	} {
		rec := httptest.NewRecorder()
		if got := validateA2ATimeout(rec, tc.in); got != tc.ok {
			t.Errorf("validateA2ATimeout(%q) = %v, want %v", tc.in, got, tc.ok)
		}
		if !tc.ok && rec.Code != http.StatusBadRequest {
			t.Errorf("validateA2ATimeout(%q) status = %d, want 400", tc.in, rec.Code)
		}
	}
}
