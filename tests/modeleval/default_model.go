package main

import (
	"context"
	"fmt"
	"sync"
)

// defaultModelMu serializes runs that change the user's personal default
// model (Bots and Code Cloud factory runs follow it).
var defaultModelMu sync.Mutex

// withDefaultModel makes m the personal default model while fn runs and
// always restores the previous default: on return, on panic, and (through
// env.Cleanup) on interrupt.
func withDefaultModel(ctx context.Context, env *Env, m ModelSpec, fn func()) error {
	defaultModelMu.Lock()
	defer defaultModelMu.Unlock()
	orig, err := env.Client.GetDefaultModel(ctx)
	if err != nil {
		return fmt.Errorf("read default model: %w", err)
	}
	var once sync.Once
	restore := func() {
		once.Do(func() {
			cctx, cancel := cleanupCtx(ctx)
			defer cancel()
			if err := env.Client.SetDefaultModel(cctx, orig.Provider, orig.Model); err != nil {
				env.logf("WARNING: could not restore default model %s/%s: %v", orig.Provider, orig.Model, err)
			}
		})
	}
	remove := env.Cleanup.Add(restore)
	defer func() { restore(); remove() }()
	if err := env.Client.SetDefaultModel(ctx, m.Provider, m.Model); err != nil {
		return fmt.Errorf("set default model: %w", err)
	}
	fn()
	return nil
}
