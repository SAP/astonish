package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	// Record the original before changing it, so a run killed without
	// cleanup (SIGKILL, crash) is repaired by the next harness start.
	if env.RestoreFile != "" {
		if err := writeDefaultModelRestore(env.RestoreFile, orig); err != nil {
			return fmt.Errorf("record default model for restore: %w", err)
		}
	}
	var once sync.Once
	restore := func() {
		once.Do(func() {
			cctx, cancel := cleanupCtx(ctx)
			defer cancel()
			if err := env.Client.SetDefaultModel(cctx, orig.Provider, orig.Model); err != nil {
				env.logf("WARNING: could not restore default model %s/%s: %v (kept %s for the next run)", orig.Provider, orig.Model, err, env.RestoreFile)
				return
			}
			if env.RestoreFile != "" {
				_ = os.Remove(env.RestoreFile)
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

// writeDefaultModelRestore records the user's default model. An existing
// record is kept: it holds the value from before an earlier, unfinished run.
func writeDefaultModelRestore(path string, orig DefaultModel) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	data, err := json.Marshal(orig)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// recoverDefaultModel restores a default model left changed by a run that
// was killed before it could clean up, then removes the record.
func recoverDefaultModel(ctx context.Context, c *Client, path string, log io.Writer) error {
	data, err := os.ReadFile(path) // #nosec G304 -- harness-owned file under the output dir
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var orig DefaultModel
	if err := json.Unmarshal(data, &orig); err != nil || orig.Model == "" {
		return fmt.Errorf("unreadable default-model record %s: remove it after checking your default model", path)
	}
	if err := c.SetDefaultModel(ctx, orig.Provider, orig.Model); err != nil {
		return fmt.Errorf("restore default model %s/%s left by an unfinished run: %w", orig.Provider, orig.Model, err)
	}
	fmt.Fprintf(log, "restored default model %s/%s left changed by an unfinished run\n", orig.Provider, orig.Model)
	return os.Remove(path)
}
