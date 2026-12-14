package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type botStageGeneration struct {
	Generation string `json:"generation"`
	Uncertain  bool   `json:"uncertain"`
	Deleted    bool   `json:"deleted"`
}

func (d *botServiceContent) generations(ctx context.Context) ([]botStageGeneration, error) {
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	if d.scope.BotID == uuid.Nil || d.scope.IntakeID != uuid.Nil {
		return nil, store.ErrBotForbidden
	}
	// Dedicated control generation has no content; inventory is confined to this
	// authenticated owner's exact Bot namespace on the server.
	control := uuid.NewSHA1(uuid.NameSpaceOID, []byte("stage-inventory:"+d.scope.BotID.String())).String()
	if err := d.do(ctx, control, sandbox.FileServiceContent, map[string]any{"op": "ensure"}, nil, io.Discard, nil); err != nil {
		return nil, err
	}
	var data bytes.Buffer
	if err := d.do(ctx, control, sandbox.FileServiceContent, map[string]any{"op": "stage_inventory"}, nil, &data, nil); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(&data)
	var result []botStageGeneration
	for decoder.More() {
		var item botStageGeneration
		if err := decoder.Decode(&item); err != nil {
			return nil, err
		}
		if !store.CanonicalFileStorageUUID(item.Generation) || len(result) >= 8192 {
			return nil, store.ErrBotInvalid
		}
		result = append(result, item)
	}
	return result, nil
}

func (d *botServiceContent) inspectStagingGC(ctx context.Context, refs map[string]struct{}, cutoff time.Time) (*BotStagingGCReport, error) {
	generations, err := d.generations(ctx)
	if err != nil {
		return nil, err
	}
	report := &BotStagingGCReport{}
	for _, gen := range generations {
		if gen.Deleted {
			continue
		}
		if gen.Uncertain {
			report.InFlight++
			continue
		}
		var keys []string
		for ref := range refs {
			prefix := "service-staged-v1/" + gen.Generation + "/"
			if key, ok := strings.CutPrefix(ref, prefix); ok {
				keys = append(keys, key)
			}
		}
		var data bytes.Buffer
		err := d.do(ctx, gen.Generation, sandbox.FileServiceContent, map[string]any{"op": "gc_content", "private": true, "cutoff": cutoff.UTC().Format(time.RFC3339Nano), "referenced": keys}, nil, &data, func(commit func() error) error { return commit() })
		if err != nil {
			return report, err
		}
		var collected sandbox.BotHomeContentGCReport
		if err := sandbox.DecodeBotHomeFileLine(data.Bytes(), &collected); err != nil {
			return report, err
		}
		report.Referenced += collected.Referenced
		report.Young += collected.Young
		report.InFlight += collected.InFlight
		report.OldUnclassified += collected.OldUnclassified
		report.Removed += collected.Removed
	}
	return report, nil
}

func (d *botServiceContent) purgeNamespace(ctx context.Context) error {
	generations, err := d.generations(ctx)
	if err != nil {
		return err
	}
	for _, gen := range generations {
		// Deleted root SQL fence authorizes exact per-generation retry, including a
		// previous uncertain purge. Keep receipt/control tombstones for reconciliation.
		if err := d.do(ctx, gen.Generation, sandbox.FileServiceArchive, map[string]any{"op": "purge"}, nil, io.Discard, func(commit func() error) error { return commit() }); err != nil {
			return err
		}
	}
	return nil
}
