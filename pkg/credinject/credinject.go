// Package credinject resolves stored credentials and injects them into
// sandboxes as environment variables or files. Drill suites and Code Cloud
// secrets use it; secret values never appear in prompts or logs.
package credinject

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// CredentialInjection declares how logical credentials are injected into a sandbox.
type CredentialInjection struct {
	Env   []EnvInjection  `yaml:"env,omitempty" json:"env,omitempty"`
	Files []FileInjection `yaml:"files,omitempty" json:"files,omitempty"`
}

// EnvInjection maps a logical credential to a container environment variable.
type EnvInjection struct {
	Credential string `yaml:"credential" json:"credential"` // logical name in the credentials map
	Var        string `yaml:"var" json:"var"`
	Field      string `yaml:"field" json:"field"`
}

// FileInjection materializes a credential field as a file inside the sandbox.
type FileInjection struct {
	Credential string `yaml:"credential" json:"credential"`
	Path       string `yaml:"path" json:"path"`
	Format     string `yaml:"format,omitempty" json:"format,omitempty"` // yaml | json | raw | dotenv
	Field      string `yaml:"field" json:"field"`
	Mode       string `yaml:"mode,omitempty" json:"mode,omitempty"` // e.g. "0600"
}

// ResolvedCredential holds a credential resolved from the encrypted store at runtime.
type ResolvedCredential struct {
	// LogicalName is how the credential is referred to (e.g., "github").
	LogicalName string
	// StoreName is the credential name in the encrypted store.
	StoreName string
	// Type is the credential type from the store; empty for a flat secret.
	Type string
	// Token holds the primary secret value (bearer token, API key value, or flat secret).
	Token string
	// Username holds the username for basic/password credentials.
	Username string
	// Password holds the password for basic/password credentials.
	Password string
	// Content holds arbitrary raw content for file materialization credentials.
	Content string
}

// ExecFunc runs a command inside a sandbox.
type ExecFunc func(command []string, env map[string]string) (stdout, stderr []byte, exitCode int, err error)

// ParseCredentialInjection decodes a credential_injection value (map, JSON
// string, or *CredentialInjection).
func ParseCredentialInjection(raw any) (*CredentialInjection, error) {
	if raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case *CredentialInjection:
		return v, nil
	case CredentialInjection:
		cp := v
		return &cp, nil
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var inj CredentialInjection
		if err := json.Unmarshal(b, &inj); err != nil {
			return nil, fmt.Errorf("credential_injection: %w", err)
		}
		return &inj, nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return nil, nil
		}
		var inj CredentialInjection
		if err := json.Unmarshal([]byte(s), &inj); err != nil {
			return nil, fmt.Errorf("credential_injection: %w", err)
		}
		return &inj, nil
	default:
		return nil, fmt.Errorf("credential_injection: unsupported type %T", raw)
	}
}

// ValidateSpec checks injection entries reference declared credentials and
// file paths are safe.
func ValidateSpec(creds map[string]string, inj *CredentialInjection) error {
	if inj == nil {
		return nil
	}
	if err := ValidateFilePaths(*inj); err != nil {
		return err
	}
	for _, spec := range inj.Env {
		if spec.Credential == "" || spec.Var == "" || spec.Field == "" {
			return fmt.Errorf("credential_injection.env: credential, var, and field are required")
		}
		if creds != nil {
			if _, ok := creds[spec.Credential]; !ok {
				return fmt.Errorf("credential_injection.env: logical credential %q not in credentials", spec.Credential)
			}
		}
	}
	for _, spec := range inj.Files {
		if spec.Credential == "" || spec.Field == "" {
			return fmt.Errorf("credential_injection.files: credential and field are required")
		}
		if creds != nil {
			if _, ok := creds[spec.Credential]; !ok {
				return fmt.Errorf("credential_injection.files: logical credential %q not in credentials", spec.Credential)
			}
		}
	}
	return nil
}

// Normalize fills in default env injection for known credentials
// (github → GH_TOKEN) when not explicitly declared.
func Normalize(creds map[string]string, inj *CredentialInjection) *CredentialInjection {
	if len(creds) == 0 {
		return inj
	}
	out := CredentialInjection{}
	if inj != nil {
		out = *inj
	}
	hasGitHubEnv := false
	for _, spec := range out.Env {
		if spec.Credential == "github" && spec.Var == "GH_TOKEN" {
			hasGitHubEnv = true
			break
		}
	}
	if _, ok := creds["github"]; ok && !hasGitHubEnv {
		out.Env = append(out.Env, EnvInjection{Credential: "github", Var: "GH_TOKEN", Field: "token"})
	}
	if len(out.Env) == 0 && len(out.Files) == 0 {
		return inj
	}
	return &out
}

// ValidateFilePaths ensures all file paths are absolute and safe.
func ValidateFilePaths(inj CredentialInjection) error {
	for _, f := range inj.Files {
		if f.Path == "" {
			return fmt.Errorf("credential_injection.files: path is required")
		}
		if !filepath.IsAbs(f.Path) {
			return fmt.Errorf("credential_injection.files: path %q must be absolute", f.Path)
		}
		if strings.Contains(f.Path, "..") {
			return fmt.Errorf("credential_injection.files: path %q must not contain ..", f.Path)
		}
	}
	return nil
}

// ResolveFileStore resolves a logical→store-name credentials map from the file store.
func ResolveFileStore(creds map[string]string, credStore *credentials.Store) (map[string]*ResolvedCredential, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	if credStore == nil {
		return nil, fmt.Errorf("credential store is not available; cannot resolve credentials")
	}
	resolved := make(map[string]*ResolvedCredential, len(creds))
	var missing []string
	for logicalName, storeName := range creds {
		rc := resolveOne(credStore, logicalName, storeName)
		if rc == nil {
			missing = append(missing, fmt.Sprintf("%s (store: %q)", logicalName, storeName))
			continue
		}
		resolved[logicalName] = rc
	}
	if len(missing) > 0 {
		return resolved, fmt.Errorf("credentials not found in store: %s", strings.Join(missing, ", "))
	}
	return resolved, nil
}

// ResolvePlatform resolves a credentials map from a platform store.
func ResolvePlatform(ctx context.Context, creds map[string]string, cs store.CredentialStore) (map[string]*ResolvedCredential, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	if cs == nil {
		return nil, fmt.Errorf("credential store is not available; cannot resolve credentials")
	}
	resolved := make(map[string]*ResolvedCredential, len(creds))
	var missing []string
	for logicalName, storeName := range creds {
		rc := resolveOnePlatform(ctx, cs, logicalName, storeName)
		if rc == nil {
			missing = append(missing, fmt.Sprintf("%s (store: %q)", logicalName, storeName))
			continue
		}
		resolved[logicalName] = rc
	}
	if len(missing) > 0 {
		return resolved, fmt.Errorf("credentials not found in store: %s", strings.Join(missing, ", "))
	}
	return resolved, nil
}

func resolveOne(credStore *credentials.Store, logicalName, storeName string) *ResolvedCredential {
	if store.IsInternalCredential(storeName) {
		return nil // daemon-only; never injected into a sandbox
	}
	if cred := credStore.Get(storeName); cred != nil {
		rc := &ResolvedCredential{LogicalName: logicalName, StoreName: storeName, Type: string(cred.Type)}
		switch cred.Type {
		case credentials.CredBearer:
			rc.Token = cred.Token
		case credentials.CredAPIKey:
			rc.Token = cred.Value
		case credentials.CredBasic, credentials.CredPassword:
			rc.Username = cred.Username
			rc.Password = cred.Password
			rc.Token = cred.Password
		case credentials.CredOAuthClientCreds, credentials.CredOAuthAuthCode:
			rc.Token = cred.AccessToken
			if rc.Token == "" {
				rc.Token = cred.Token
			}
		case credentials.CredRawContent:
			rc.Content = cred.Content
		}
		return rc
	}
	if secret := credStore.GetSecret(storeName); secret != "" {
		return &ResolvedCredential{LogicalName: logicalName, StoreName: storeName, Token: secret}
	}
	return nil
}

func resolveOnePlatform(ctx context.Context, cs store.CredentialStore, logicalName, storeName string) *ResolvedCredential {
	if store.IsInternalCredential(storeName) {
		return nil // daemon-only; never injected into a sandbox
	}
	if cred := cs.Get(ctx, storeName); cred != nil {
		rc := &ResolvedCredential{LogicalName: logicalName, StoreName: storeName, Type: cred.Type}
		switch cred.Type {
		case store.CredBearer:
			rc.Token = cred.Token
		case store.CredAPIKey:
			rc.Token = cred.Value
		case store.CredBasic, store.CredPassword:
			rc.Username = cred.Username
			rc.Password = cred.Password
			rc.Token = cred.Password
		case store.CredOAuthClientCreds, store.CredOAuthAuthCode:
			rc.Token = cred.AccessToken
			if rc.Token == "" {
				rc.Token = cred.Token
			}
		case store.CredRawContent:
			rc.Content = cred.Content
		}
		return rc
	}
	if secret := cs.GetSecret(ctx, storeName); secret != "" {
		return &ResolvedCredential{LogicalName: logicalName, StoreName: storeName, Token: secret}
	}
	return nil
}

// BuildEnv builds the sandbox environment from a credentials map and injection
// spec. ownerKey is used for audit logs only (e.g. the suite name).
func BuildEnv(ctx context.Context, creds map[string]string, inj *CredentialInjection, resolved map[string]*ResolvedCredential, cs store.CredentialStore, ownerKey string) (map[string]string, error) {
	if inj == nil || len(inj.Env) == 0 {
		return nil, nil
	}
	env := make(map[string]string)
	for _, spec := range inj.Env {
		if spec.Var == "" || spec.Credential == "" || spec.Field == "" {
			return nil, fmt.Errorf("credential_injection.env: credential, var, and field are required")
		}
		storeName, ok := creds[spec.Credential]
		if !ok {
			return nil, fmt.Errorf("credential_injection.env: logical credential %q not in credentials map", spec.Credential)
		}
		value, err := extractField(ctx, cs, storeName, spec.Field, resolved[spec.Credential])
		if err != nil {
			return nil, fmt.Errorf("credential_injection.env[%s]: %w", spec.Var, err)
		}
		if value == "" {
			return nil, fmt.Errorf("credential_injection.env[%s]: field %q resolved to empty value", spec.Var, spec.Field)
		}
		env[spec.Var] = value
		LogAudit(ownerKey, "", spec.Credential, "env", spec.Var, "")
	}
	return env, nil
}

// MaterializeFiles writes injection files into a sandbox via Backend.PushFile.
func MaterializeFiles(ctx context.Context, backend sandbox.Backend, sessionID string, creds map[string]string, inj *CredentialInjection, resolved map[string]*ResolvedCredential, cs store.CredentialStore, ownerKey string) error {
	if backend == nil || sessionID == "" || inj == nil || len(inj.Files) == 0 {
		return nil
	}
	if err := ValidateFilePaths(*inj); err != nil {
		return err
	}
	for _, spec := range inj.Files {
		if spec.Credential == "" || spec.Field == "" {
			return fmt.Errorf("credential_injection.files: credential and field are required")
		}
		storeName, ok := creds[spec.Credential]
		if !ok {
			return fmt.Errorf("credential_injection.files: logical credential %q not in credentials map", spec.Credential)
		}
		content, err := extractField(ctx, cs, storeName, spec.Field, resolved[spec.Credential])
		if err != nil {
			return fmt.Errorf("credential_injection.files[%s]: %w", spec.Path, err)
		}
		if content == "" {
			return fmt.Errorf("credential_injection.files[%s]: field %q resolved to empty value", spec.Path, spec.Field)
		}
		mode := os.FileMode(0o600)
		if spec.Mode != "" {
			var parsed os.FileMode
			if _, scanErr := fmt.Sscanf(spec.Mode, "%o", &parsed); scanErr == nil {
				mode = parsed
			}
		}
		if err := backend.PushFile(ctx, sessionID, spec.Path, strings.NewReader(content), mode); err != nil {
			return fmt.Errorf("credential_injection.files[%s]: %w", spec.Path, err)
		}
		LogAudit(ownerKey, sessionID, spec.Credential, "file", spec.Path, spec.Format)
	}
	return nil
}

// MaterializeFilesExec writes injection files through a shell exec function,
// for sandboxes where PushFile is unavailable.
func MaterializeFilesExec(ctx context.Context, execFn ExecFunc, creds map[string]string, inj *CredentialInjection, resolved map[string]*ResolvedCredential, cs store.CredentialStore, ownerKey string) error {
	if execFn == nil || inj == nil || len(inj.Files) == 0 {
		return nil
	}
	if err := ValidateFilePaths(*inj); err != nil {
		return err
	}
	for _, spec := range inj.Files {
		storeName, ok := creds[spec.Credential]
		if !ok {
			return fmt.Errorf("credential_injection.files: logical credential %q not in credentials map", spec.Credential)
		}
		content, err := extractField(ctx, cs, storeName, spec.Field, resolved[spec.Credential])
		if err != nil {
			return fmt.Errorf("credential_injection.files[%s]: %w", spec.Path, err)
		}
		if content == "" {
			return fmt.Errorf("credential_injection.files[%s]: empty content", spec.Path)
		}
		mode := "0600"
		if spec.Mode != "" {
			mode = spec.Mode
		}
		// Write via base64 to avoid shell escaping issues with multiline YAML/JSON.
		cmd := fmt.Sprintf("mkdir -p %q && printf %%s %q | base64 -d > %q && chmod %s %q",
			filepath.Dir(spec.Path),
			base64.StdEncoding.EncodeToString([]byte(content)),
			spec.Path,
			mode,
			spec.Path,
		)
		_, stderr, exitCode, err := execFn([]string{"sh", "-c", cmd}, nil)
		if err != nil {
			return fmt.Errorf("credential_injection.files[%s]: exec: %w", spec.Path, err)
		}
		if exitCode != 0 {
			return fmt.Errorf("credential_injection.files[%s]: exit %d: %s", spec.Path, exitCode, string(stderr))
		}
		LogAudit(ownerKey, "", spec.Credential, "file", spec.Path, spec.Format)
	}
	return nil
}

func extractField(ctx context.Context, cs store.CredentialStore, storeName, field string, resolved *ResolvedCredential) (string, error) {
	if cs != nil {
		if adapter := credentials.NewStoreAdapter(cs); adapter != nil {
			if val := credentials.ResolveField(adapter, storeName, field); val != "" {
				return val, nil
			}
		}
	}
	if resolved != nil {
		switch field {
		case "token", "value":
			if resolved.Token != "" {
				return resolved.Token, nil
			}
		case "password":
			if resolved.Password != "" {
				return resolved.Password, nil
			}
		case "username":
			if resolved.Username != "" {
				return resolved.Username, nil
			}
		case "content":
			if resolved.Content != "" {
				return resolved.Content, nil
			}
		}
	}
	return "", fmt.Errorf("credential %q field %q not found", storeName, field)
}

// LogAudit records a credential injection event without secret values.
func LogAudit(ownerKey, sessionID, logicalCred, injectedAs, target, format string) {
	slog.Info("credential injected",
		"component", "credential-injection-audit",
		"owner", ownerKey,
		"session_id", sessionID,
		"logical_cred", logicalCred,
		"injected_as", injectedAs,
		"target", target,
		"format", format,
	)
}
