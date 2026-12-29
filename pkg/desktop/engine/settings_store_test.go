package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// brokenStoreSettings is a fake whose credential store cannot be opened.
type brokenStoreSettings struct{ *fakeSettings }

func (brokenStoreSettings) CredentialStoreError() error {
	return errors.New("decrypt: cipher: message authentication failed")
}

func (b brokenStoreSettings) SaveProvider(ctx context.Context, name, typeID string, fields map[string]string, create bool) error {
	return fmt.Errorf("%w: decrypt failed", ErrCredentialStoreUnavailable)
}

func TestSettingsRoutesReportUnreadableCredentialStore(t *testing.T) {
	e := startSettingsEngine(t, brokenStoreSettings{newFakeSettings()})
	code, out := e.call(t, "GET", pathProviders, "")
	if code != 200 || !strings.Contains(out, `"credentialStoreError"`) {
		t.Fatalf("list = %d %s", code, out)
	}
	if strings.Contains(out, "message authentication failed") {
		t.Fatalf("raw cipher error leaked to the UI: %s", out)
	}
	code, out = e.call(t, "POST", pathProviders, `{"name":"p","type":"openai_compat","fields":{"api_key":"k"}}`)
	if code != 409 || !strings.Contains(out, `"code":"credential_store_unavailable"`) {
		t.Fatalf("create = %d %s", code, out)
	}
	// A healthy store reports nothing.
	ok := startSettingsEngine(t, newFakeSettings())
	if _, out := ok.call(t, "GET", pathProviders, ""); strings.Contains(out, "credentialStoreError") {
		t.Fatalf("healthy list = %s", out)
	}
}
