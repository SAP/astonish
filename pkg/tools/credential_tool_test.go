package tools

import (
	"testing"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
)

// setupCredentialStore creates a temp credential store and sets it as the global.
// Returns a cleanup function.
func setupCredentialStore(t *testing.T) func() {
	t.Helper()
	dir := t.TempDir()
	store, err := credentials.Open(dir)
	if err != nil {
		t.Fatalf("failed to open credential store: %v", err)
	}
	old := credentialStoreVar
	credentialStoreVar = store
	return func() { credentialStoreVar = old }
}

func TestSaveCredential_PasswordType(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	result, err := saveCredential(nil, SaveCredentialArgs{
		Name:     "proxmox-ssh",
		Type:     "password",
		Username: "root",
		Password: "my-secret-pass",
	})
	if err != nil {
		t.Fatalf("saveCredential: %v", err)
	}
	if result.Status != "saved" {
		t.Errorf("status = %q, want %q: %s", result.Status, "saved", result.Message)
	}

	// Verify it was stored
	cred := credentialStoreVar.Get("proxmox-ssh")
	if cred == nil {
		t.Fatal("credential not found after save")
	}
	if cred.Type != credentials.CredPassword {
		t.Errorf("type = %q, want %q", cred.Type, credentials.CredPassword)
	}
	if cred.Username != "root" {
		t.Errorf("username = %q, want %q", cred.Username, "root")
	}
	if cred.Password != "my-secret-pass" {
		t.Errorf("password = %q, want %q", cred.Password, "my-secret-pass")
	}
}

func TestSaveCredential_PasswordRequiresUsername(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	result, err := saveCredential(nil, SaveCredentialArgs{
		Name:     "no-user",
		Type:     "password",
		Password: "some-pass",
	})
	if err != nil {
		t.Fatalf("saveCredential: %v", err)
	}
	if result.Status != "error" {
		t.Errorf("expected error status, got %q: %s", result.Status, result.Message)
	}
}

func TestResolveCredential_Password(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	// Save a password credential
	credentialStoreVar.Set("ssh-test", &credentials.Credential{
		Type:     credentials.CredPassword,
		Username: "admin",
		Password: "secret123",
	})

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "ssh-test"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	if result.Status != "ok" {
		t.Errorf("status = %q, want %q: %s", result.Status, "ok", result.Message)
	}
	if result.Type != "password" {
		t.Errorf("type = %q, want %q", result.Type, "password")
	}
	// Username is non-secret, returned as plaintext
	if result.Username != "admin" {
		t.Errorf("username = %q, want %q", result.Username, "admin")
	}
	// Password is a secret, returned as placeholder
	wantPass := credentials.FormatPlaceholder("ssh-test", "password")
	if result.Password != wantPass {
		t.Errorf("password = %q, want placeholder %q", result.Password, wantPass)
	}
}

func TestResolveCredential_Basic(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	credentialStoreVar.Set("http-basic", &credentials.Credential{
		Type:     credentials.CredBasic,
		Username: "user",
		Password: "pass",
	})

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "http-basic"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	if result.Status != "ok" {
		t.Errorf("status = %q, want %q", result.Status, "ok")
	}
	// Username is non-secret, password is a placeholder
	if result.Username != "user" {
		t.Errorf("username = %q, want %q", result.Username, "user")
	}
	wantPass := credentials.FormatPlaceholder("http-basic", "password")
	if result.Password != wantPass {
		t.Errorf("password = %q, want placeholder %q", result.Password, wantPass)
	}
}

func TestResolveCredential_Bearer(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	credentialStoreVar.Set("my-bearer", &credentials.Credential{
		Type:  credentials.CredBearer,
		Token: "tok-123",
	})

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "my-bearer"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	// Token is a secret, returned as placeholder
	wantToken := credentials.FormatPlaceholder("my-bearer", "token")
	if result.Token != wantToken {
		t.Errorf("token = %q, want placeholder %q", result.Token, wantToken)
	}
}

func TestResolveCredential_APIKey(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	credentialStoreVar.Set("my-api", &credentials.Credential{
		Type:   credentials.CredAPIKey,
		Header: "X-Key",
		Value:  "sk-abc",
	})

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "my-api"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	// Header is non-secret, value is a placeholder
	if result.Header != "X-Key" {
		t.Errorf("header = %q, want %q", result.Header, "X-Key")
	}
	wantValue := credentials.FormatPlaceholder("my-api", "value")
	if result.Value != wantValue {
		t.Errorf("value = %q, want placeholder %q", result.Value, wantValue)
	}
}

func TestResolveCredential_OAuth_NoSecret(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	credentialStoreVar.Set("my-oauth", &credentials.Credential{
		Type:         credentials.CredOAuthClientCreds,
		AuthURL:      "https://auth.example.com/token",
		ClientID:     "client-123",
		ClientSecret: "super-secret",
	})

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "my-oauth"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	if result.AuthURL != "https://auth.example.com/token" {
		t.Errorf("auth_url = %q", result.AuthURL)
	}
	if result.ClientID != "client-123" {
		t.Errorf("client_id = %q", result.ClientID)
	}
	// Client secret should NOT be returned
	if result.Password != "" || result.Token != "" || result.Value != "" {
		t.Error("OAuth resolve should not expose secret fields")
	}
}

func TestResolveCredential_NotFound(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "nonexistent"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	if result.Status != "error" {
		t.Errorf("status = %q, want %q", result.Status, "error")
	}
}

func TestResolveCredential_NoStore(t *testing.T) {
	old := credentialStoreVar
	credentialStoreVar = nil
	defer func() { credentialStoreVar = old }()

	result, err := resolveCredential(nil, ResolveCredentialArgs{Name: "test"})
	if err != nil {
		t.Fatalf("resolveCredential: %v", err)
	}
	if result.Status != "error" {
		t.Errorf("status = %q, want %q", result.Status, "error")
	}
}

func TestTestCredential_PasswordType(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()

	credentialStoreVar.Set("ssh-test", &credentials.Credential{
		Type:     credentials.CredPassword,
		Username: "root",
		Password: "pass",
	})

	result, err := testCredential(nil, TestCredentialArgs{Name: "ssh-test"})
	if err != nil {
		t.Fatalf("testCredential: %v", err)
	}
	if result.Status != "ok" {
		t.Errorf("status = %q, want %q: %s", result.Status, "ok", result.Message)
	}
}

func TestResolveCredential_InternalHidden(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()
	name := store.InternalCredentialPrefix + "code-cloud-github"
	if err := credentialStoreVar.Set(name, &credentials.Credential{Type: credentials.CredBearer, Token: "gho_internal"}); err != nil {
		t.Fatal(err)
	}
	res, err := resolveCredential(nil, ResolveCredentialArgs{Name: name})
	if err != nil || res.Status != "error" || res.Token != "" {
		t.Fatalf("internal credential resolved: %+v %v", res, err)
	}
	tr, _ := testCredential(nil, TestCredentialArgs{Name: name})
	if tr.Status != "error" {
		t.Fatalf("test_credential reached internal credential: %+v", tr)
	}
	sr, _ := saveCredential(nil, SaveCredentialArgs{Name: name, Type: "bearer", Token: "x"})
	if sr.Status != "error" {
		t.Fatalf("save_credential allowed reserved name: %+v", sr)
	}
	rr, _ := removeCredential(nil, RemoveCredentialArgs{Name: name})
	if rr.Status != "error" || credentialStoreVar.Get(name) == nil {
		t.Fatalf("remove_credential removed internal credential: %+v", rr)
	}
}

func TestListCredentials_InternalHidden(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()
	_ = credentialStoreVar.Set(store.InternalCredentialPrefix+"code-cloud-github", &credentials.Credential{Type: credentials.CredBearer, Token: "gho_internal"})
	_ = credentialStoreVar.Set("visible", &credentials.Credential{Type: credentials.CredBearer, Token: "tok"})
	res, err := listCredentials(nil, ListCredentialsArgs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Credentials {
		if store.IsInternalCredential(c.Name) {
			t.Fatalf("internal credential listed: %+v", res.Credentials)
		}
	}
	if len(res.Credentials) != 1 || res.Credentials[0].Name != "visible" {
		t.Fatalf("credentials = %+v", res.Credentials)
	}
}

// validate_fleet_plan must not resolve a daemon-only credential (it would
// run gh on the host with the user's Code Cloud GitHub token).
func TestValidateFleetPlanCredentials_InternalRefused(t *testing.T) {
	cleanup := setupCredentialStore(t)
	defer cleanup()
	name := store.InternalCredentialPrefix + "code-cloud-github"
	_ = credentialStoreVar.Set(name, &credentials.Credential{Type: credentials.CredBearer, Token: "gho_internal"})
	checks, gh := validateCredentials(nil, map[string]string{"github": name})
	if gh != "" || len(checks) != 1 || checks[0].Status != "failed" {
		t.Fatalf("internal credential resolved by validate_fleet_plan: token=%q checks=%+v", gh, checks)
	}
}
