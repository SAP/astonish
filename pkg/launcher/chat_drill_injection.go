package launcher

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/drill"
	"github.com/SAP/astonish/pkg/fleet"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/tool"
)

// drillStepContext exposes the bound caller's values while taking deadline and
// cancellation from the drill runner's per-step context.
type drillStepContext struct {
	tool.Context
	step context.Context
}

func (c drillStepContext) Deadline() (time.Time, bool) { return c.step.Deadline() }
func (c drillStepContext) Done() <-chan struct{}       { return c.step.Done() }
func (c drillStepContext) Err() error                  { return c.step.Err() }

// injectScopedDrillCredentials materializes a suite's explicit credential files
// into one sandbox. check and authorize are trusted runtime hooks, never YAML.
func injectScopedDrillCredentials(ctx tool.Context, suite *drill.LoadedSuite, redactor *credentials.Redactor, target sandbox.Backend, physicalID string, check func(context.Context) error, authorize func(context.Context, map[string]any) error) error {
	if suite == nil || suite.Config == nil {
		return nil
	}
	// No fleet-plan/template fallback: only this owner-scoped suite's explicit
	// mapping is eligible. Only a keyed reference enters the reviewed action.
	spec, err := drill.SpecFromSuite(suite.Name, suite.Config.SuiteConfig)
	if err != nil {
		return fmt.Errorf("drill injection: %s", redactor.Redact(err.Error()))
	}
	if spec == nil || !spec.HasWork() {
		return nil
	}
	if len(spec.Injection.Env) != 0 {
		return fmt.Errorf("%w: drill environment injection needs a pinned node environment adapter; use explicit credential files", store.ErrSessionFileUnsupported)
	}
	for _, file := range spec.Injection.Files {
		switch file.Field {
		case "token", "value", "password", "username", "content":
		default:
			return fmt.Errorf("%w: static drill credential field required", store.ErrSessionFileUnsupported)
		}
	}
	if target == nil || physicalID == "" || check == nil || authorize == nil || redactor == nil {
		return fmt.Errorf("%w: scoped drill credential injector is unavailable", store.ErrSessionFileUnsupported)
	}
	if err := check(ctx); err != nil {
		return err
	}
	cs := store.CredentialStoreFromContext(ctx)
	if cs == nil {
		return store.ErrSessionFileUnsupported
	}
	// The resolver reads stored fields only (no OAuth/network refresh).
	resolved, err := fleet.ResolveCredentialsPlatformMap(ctx, spec.Credentials, cs)
	if err != nil {
		return fmt.Errorf("drill injection: %s", redactor.Redact(err.Error()))
	}
	for _, c := range resolved {
		for _, value := range []string{c.Token, c.Password, c.Username, c.Content} {
			if value != "" {
				redactor.AddSecret("drill-injection", value)
			}
		}
	}
	payloadRef, err := drillPayloadReference(resolved)
	if err != nil {
		return store.ErrSessionFileUnsupported
	}
	action := map[string]any{"suite_name": suite.Name, "credentials": spec.Credentials, "credential_injection": spec.Injection, "sandbox_id": physicalID, "payload_ref": payloadRef}
	if err := authorize(ctx, action); err != nil {
		return err
	}
	backend := drillInjectionBackend{Backend: target, check: check, physicalID: physicalID}
	// nil cs is intentional: the materializer uses only the resolved static
	// snapshot and cannot refresh credentials on the daemon.
	if err := fleet.MaterializeInjectionFilesFromSpec(ctx, backend, physicalID, spec.Credentials, spec.Injection, resolved, nil, spec.OwnerKey); err != nil {
		return fmt.Errorf("drill injection: %s", redactor.Redact(err.Error()))
	}
	return nil
}

// The key never leaves this process, so only the HMAC reference of a payload
// may be persisted in an approval, never secret bytes.
var drillPayloadKey = func() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil
	}
	return key
}()

func drillPayloadReference(resolved map[string]*fleet.ResolvedCredential) (string, error) {
	if len(drillPayloadKey) != 32 {
		return "", store.ErrSessionFileUnsupported
	}
	raw, err := json.Marshal(resolved)
	if err != nil {
		return "", err
	}
	defer clear(raw)
	mac := hmac.New(sha256.New, drillPayloadKey)
	mac.Write([]byte("bot-drill-payload-v1\x00"))
	mac.Write(raw)
	return "drill-payload-v1:" + hex.EncodeToString(mac.Sum(nil)), nil
}

type drillInjectionBackend struct {
	sandbox.Backend
	check      func(context.Context) error
	physicalID string
}

func (b drillInjectionBackend) PushFile(ctx context.Context, id, path string, content io.Reader, mode os.FileMode) error {
	if id != b.physicalID {
		return store.ErrSessionFileForbidden
	}
	if err := b.check(ctx); err != nil {
		return err
	}
	return b.Backend.PushFile(ctx, b.physicalID, path, content, mode)
}
