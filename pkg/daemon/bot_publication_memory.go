package daemon

import (
	"context"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func (w *BotWorker) indexPublication(ctx context.Context, repo store.BotStore, p *store.BotPublication) error {
	// Old unit compositions without a file backend cannot exercise file-first IO.
	if w.config.Sandbox == nil {
		return nil
	}
	backend, ok := w.config.Sandbox.(sandbox.BotHomeBackend)
	if !ok {
		return nil
	}
	if _, ok := w.config.Sandbox.(sandbox.BotHomeFilesBackend); !ok {
		// Legacy/unit compositions can execute a Bot run without the optional
		// retained-file capability. They cannot maintain MEMORY.md, but that is
		// not a failed publication or a reason to turn a settled run into error.
		return nil
	}
	receipts, ok := repo.(store.BotPublicationMemoryStore)
	if !ok {
		return store.ErrBotUnsupported
	}
	b, err := repo.Get(ctx, p.BotID)
	if err != nil {
		return err
	}
	// A question-only title has a durable conversation, but deliberately no
	// physical Home. Its waiting receipt cannot be indexed into retained files.
	if b.Home.ID == (store.RunID{}) && len(p.Artifacts) == 0 {
		run, readErr := repo.GetRun(ctx, p.BotID, p.RunID)
		if readErr != nil {
			return readErr
		}
		if run.TitleConfirmation != nil && run.TitleConfirmation.ValidateBinding(*run, b.OwnerID) == nil {
			// The answer has already queued this run, but its immutable waiting
			// publication still predates physical Home provisioning. Check that
			// exact committed receipt, not the mutable run's current status.
			waiting, err := receipts.ReadMemoryPublication(ctx, p.BotID, p.RunID, p.ReportSequence)
			if err != nil {
				return fmt.Errorf("read title waiting publication sequence %d: %w", p.ReportSequence, err)
			}
			if waiting != nil && waiting.Status == store.RunWaitingApproval && waiting.Publication.BotID == p.BotID && waiting.Publication.RunID == p.RunID && waiting.Publication.ReportSequence == p.ReportSequence && len(waiting.Publication.Artifacts) == 0 {
				return nil
			}
		}
	}
	files := &launcher.BotHomeManager{Backend: backend, Bots: repo, Scope: b.Scope}
	files.AuthorizeFileCommit = func(c context.Context, h store.BotHomeBinding, commit func() error) error {
		return receipts.WithBotPublicationFileCommit(c, h, p.RunID, p.ReportSequence, commit)
	}
	index := bot.MemoryIndex{Files: files, Receipts: bot.PublicationMemoryResolver{Store: receipts, Files: files}}
	for attempt := 0; attempt < 3; attempt++ {
		_, err = index.Update(ctx, p.BotID, bot.MemoryIndexReceipt{RunID: p.RunID, Publication: p.ReportSequence})
		if errors.Is(err, bot.ErrMemoryIndexNotSettled) {
			return nil
		}
		if !errors.Is(err, store.ErrBotConflict) {
			return err
		}
	}
	return fmt.Errorf("index publication sequence %d: %w", p.ReportSequence, err)
}
