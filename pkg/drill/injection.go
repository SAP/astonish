package drill

import (
	"context"
	"fmt"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/credinject"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// InjectionSpec is a credentials map + injection manifest for drill suites.
type InjectionSpec struct {
	OwnerKey    string // suite name (audit)
	Credentials map[string]string
	Injection   *credinject.CredentialInjection
}

// HasWork reports whether any env or file injection is declared.
func (s *InjectionSpec) HasWork() bool {
	if s == nil || s.Injection == nil {
		return false
	}
	return len(s.Injection.Env) > 0 || len(s.Injection.Files) > 0
}

// SuiteInjection converts suite YAML injection types to credinject types.
func SuiteInjection(inj *config.SuiteCredentialInjection) *credinject.CredentialInjection {
	if inj == nil {
		return nil
	}
	out := &credinject.CredentialInjection{
		Env:   make([]credinject.EnvInjection, 0, len(inj.Env)),
		Files: make([]credinject.FileInjection, 0, len(inj.Files)),
	}
	for _, e := range inj.Env {
		out.Env = append(out.Env, credinject.EnvInjection{Credential: e.Credential, Var: e.Var, Field: e.Field})
	}
	for _, f := range inj.Files {
		out.Files = append(out.Files, credinject.FileInjection{
			Credential: f.Credential,
			Path:       f.Path,
			Format:     f.Format,
			Field:      f.Field,
			Mode:       f.Mode,
		})
	}
	if len(out.Env) == 0 && len(out.Files) == 0 {
		return nil
	}
	return out
}

// SpecFromSuite builds an injection spec from suite_config when declared.
func SpecFromSuite(suiteName string, sc *config.DrillSuiteConfig) (*InjectionSpec, error) {
	if sc == nil {
		return nil, nil
	}
	inj := SuiteInjection(sc.CredentialInjection)
	if len(sc.Credentials) == 0 && inj == nil {
		return nil, nil
	}
	if inj == nil {
		inj = &credinject.CredentialInjection{}
	}
	inj = credinject.Normalize(sc.Credentials, inj)
	if err := credinject.ValidateSpec(sc.Credentials, inj); err != nil {
		return nil, err
	}
	if inj == nil || (len(inj.Env) == 0 && len(inj.Files) == 0) {
		return nil, nil
	}
	owner := suiteName
	if owner == "" {
		owner = "drill-suite"
	}
	return &InjectionSpec{OwnerKey: owner, Credentials: sc.Credentials, Injection: inj}, nil
}

// ResolveInjectionSpec returns the suite-declared injection spec (nil when none).
func ResolveInjectionSpec(_ context.Context, suiteName string, sc *config.DrillSuiteConfig) (*InjectionSpec, error) {
	return SpecFromSuite(suiteName, sc)
}

// InjectionTarget describes where to apply env/files for a drill sandbox.
type InjectionTarget struct {
	SessionID  string
	LazyClient *sandbox.LazyNodeClient
	Backend    sandbox.Backend // OpenShell/K8s PushFile path
	// ExecIncus writes files via shell when Backend.PushFile is unavailable (Incus).
	ExecIncus func(command []string, env map[string]string) (stdout, stderr []byte, exitCode int, err error)
}

// ApplyCredentialInjection resolves secrets and materializes env+files into the sandbox.
// Fail-closed: returns an error if the spec declares work but credentials cannot be resolved
// or materialization fails.
func ApplyCredentialInjection(ctx context.Context, spec *InjectionSpec, cs store.CredentialStore, fileStore *credentials.Store, target InjectionTarget) (env map[string]string, err error) {
	if spec == nil || !spec.HasWork() {
		return nil, nil
	}
	if err := credinject.ValidateSpec(spec.Credentials, spec.Injection); err != nil {
		return nil, err
	}

	var resolved map[string]*credinject.ResolvedCredential
	switch {
	case cs != nil:
		resolved, err = credinject.ResolvePlatform(ctx, spec.Credentials, cs)
	case fileStore != nil:
		resolved, err = credinject.ResolveFileStore(spec.Credentials, fileStore)
	default:
		return nil, fmt.Errorf("credential store is not available; cannot inject suite credentials")
	}
	if err != nil {
		return nil, err
	}

	env, err = credinject.BuildEnv(ctx, spec.Credentials, spec.Injection, resolved, cs, spec.OwnerKey)
	if err != nil {
		return nil, err
	}

	if target.LazyClient != nil && len(env) > 0 {
		if target.LazyClient.Env == nil {
			target.LazyClient.Env = map[string]string{}
		}
		for k, v := range env {
			target.LazyClient.Env[k] = v
		}
		if target.LazyClient.IsInitialized() {
			if restartErr := target.LazyClient.RestartNode(); restartErr != nil {
				// Env is still set for the next node start; file injection can proceed.
				_ = restartErr
			}
		}
	}

	if len(spec.Injection.Files) == 0 {
		return env, nil
	}

	switch {
	case target.Backend != nil && target.SessionID != "":
		err = credinject.MaterializeFiles(ctx, target.Backend, target.SessionID, spec.Credentials, spec.Injection, resolved, cs, spec.OwnerKey)
	case target.ExecIncus != nil:
		err = credinject.MaterializeFilesExec(ctx, target.ExecIncus, spec.Credentials, spec.Injection, resolved, cs, spec.OwnerKey)
	default:
		err = fmt.Errorf("credential_injection.files: no sandbox target available to materialize files")
	}
	if err != nil {
		return env, err
	}
	return env, nil
}
