package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSSODeviceUserCodeDisplay(t *testing.T) {
	var response ssoDeviceInitResponse
	if err := json.Unmarshal([]byte(`{"device_code":"secret-poll-code","user_code":"ABCD-EFGH","verify_url":"https://example.test/api/auth/sso/verify/public-session","expires_in":600,"interval":2}`), &response); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := response.displayUserCode(&output); err != nil {
		t.Fatal(err)
	}
	want := "Authorize only the CLI you started. Enter this code in your browser: ABCD-EFGH\n"
	if output.String() != want {
		t.Fatalf("output = %q, want %q", output.String(), want)
	}
	if response.DeviceCode != "secret-poll-code" || response.VerifyURL != "https://example.test/api/auth/sso/verify/public-session" {
		t.Fatalf("display changed polling code or public URL: %#v", response)
	}
}

func TestSSODeviceUserCodeRequired(t *testing.T) {
	for _, code := range []string{"", " ", "\t\n"} {
		t.Run(code, func(t *testing.T) {
			var output bytes.Buffer
			response := ssoDeviceInitResponse{DeviceCode: "secret-poll-code", UserCode: code}
			if err := response.displayUserCode(&output); err == nil {
				t.Fatal("missing user code accepted")
			}
			if output.Len() != 0 {
				t.Fatalf("invalid response displayed: %q", output.String())
			}
		})
	}
}

type ssoFailingWriter struct{ err error }

func (w ssoFailingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestSSODeviceUserCodeDisplayFailure(t *testing.T) {
	writeErr := errors.New("stderr unavailable")
	response := ssoDeviceInitResponse{UserCode: "ABCD-EFGH"}
	if err := response.displayUserCode(ssoFailingWriter{err: writeErr}); !errors.Is(err, writeErr) {
		t.Fatalf("display error = %v, want %v", err, writeErr)
	}
}

func TestSSOConsumersRejectMissingUserCode(t *testing.T) {
	consumers := []struct {
		name  string
		login func(string, string, func(string)) error
	}{
		{"LoginWithSSO", func(url, provider string, status func(string)) error {
			_, err := LoginWithSSO(url, provider, status)
			return err
		}},
		{"IssueTokenSSO", func(url, provider string, status func(string)) error {
			_, err := IssueTokenSSO(url, provider, status)
			return err
		}},
	}
	for _, consumer := range consumers {
		t.Run(consumer.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodPost || r.URL.Path != "/api/auth/sso/init" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"device_code":"secret-poll-code","verify_url":"https://example.test/public-session","expires_in":600,"interval":2}`))
			}))
			defer server.Close()
			var statuses []string
			err := consumer.login(server.URL, "provider", func(status string) { statuses = append(statuses, status) })
			if err == nil || !strings.Contains(err.Error(), "SSO user code") {
				t.Fatalf("error = %v, want missing-user-code error", err)
			}
			if len(statuses) != 0 {
				t.Fatalf("invalid response reached browser/poll status: %v", statuses)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want init only", requests)
			}
		})
	}
}
