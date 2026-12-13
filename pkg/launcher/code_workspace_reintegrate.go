package launcher

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/gitutil"
	"github.com/SAP/astonish/pkg/provider/routing"
	"github.com/SAP/astonish/pkg/tui/backend"
	adkmodel "google.golang.org/adk/model"
	"google.golang.org/genai"
)

var _ backend.CodeReintegrationBackend = (*localAgentBackend)(nil)
var _ backend.CodeReintegrationBackend = (*lazyCodeBackend)(nil)

const reintegrateUnavailable = "/reintegrate is available only in a Code session that owns a workspace"

func (b *localAgentBackend) reintegrationContext() (*codeWorkspaceContext, error) {
	w := b.workspace
	if w == nil || w.manager == nil || w.record == nil || w.lease == nil {
		return nil, errors.New(reintegrateUnavailable)
	}
	return w, nil
}

func (b *localAgentBackend) reintegrationStatus(w *codeWorkspaceContext, st gitutil.ReintegrationState) backend.ReintegrationStatus {
	return backend.ReintegrationStatus{
		Phase:           backend.ReintegrationPhase(st.Phase),
		SourceBranch:    st.SourceBranch,
		WorkspaceBranch: st.WorkspaceBranch,
		SourceTip:       st.SourceTip,
		Conflicts:       st.Conflicts,
		TargetDirty:     st.TargetDirty,
		CommitSHA:       st.CommitSHA,
		Subject:         st.Subject,
		StashRef:        st.StashRef,
		OriginalRoot:    w.project.OriginalRoot,
		WorkspaceRoot:   w.record.Root,
	}
}

func reintegrationError(err error) error {
	if errors.Is(err, gitutil.ErrReintegrateSourceMoved) {
		return fmt.Errorf("%w: %v", backend.ErrReintegrateSourceMoved, err)
	}
	return err
}

func (b *localAgentBackend) PrepareReintegration(ctx context.Context) (backend.ReintegrationStatus, error) {
	w, err := b.reintegrationContext()
	if err != nil {
		return backend.ReintegrationStatus{}, err
	}
	st, err := w.manager.PrepareReintegration(ctx, w.project, w.record.ID)
	return b.reintegrationStatus(w, st), reintegrationError(err)
}

func (b *localAgentBackend) FinishReintegration(ctx context.Context, allowStash bool, expectedSourceTip string) (backend.ReintegrationStatus, error) {
	w, err := b.reintegrationContext()
	if err != nil {
		return backend.ReintegrationStatus{}, err
	}
	msg := b.reintegrationMessage(ctx, w, expectedSourceTip)
	st, err := w.manager.FinishReintegration(ctx, w.project, w.record.ID, gitutil.ReintegrationFinishOptions{Message: msg, AllowStash: allowStash, ExpectedSourceTip: expectedSourceTip})
	out := b.reintegrationStatus(w, st)
	if errors.Is(err, gitutil.ErrReintegrateNeedsStash) {
		out.NeedsStash = true
		out.SourceTip = expectedSourceTip
		return out, nil
	}
	return out, reintegrationError(err)
}

func (b *localAgentBackend) CompleteReintegrationStashPop(ctx context.Context) (backend.ReintegrationStatus, error) {
	w, err := b.reintegrationContext()
	if err != nil {
		return backend.ReintegrationStatus{}, err
	}
	st, err := w.manager.CompleteStashPop(ctx, w.project, w.record.ID)
	return b.reintegrationStatus(w, st), reintegrationError(err)
}

// reintegrationMessage asks the session model for a squash commit message.
// Any failure falls back to the session title, then a fixed subject.
func (b *localAgentBackend) reintegrationMessage(ctx context.Context, w *codeWorkspaceContext, sourceTip string) string {
	b.mu.Lock()
	title := strings.TrimSpace(b.title)
	b.mu.Unlock()
	fallback := title
	if fallback == "" {
		fallback = "astonish: reintegrate workspace " + w.record.ID[:min(8, len(w.record.ID))]
	}
	var llm adkmodel.LLM
	if b.result != nil {
		llm = b.result.LLM
	}
	if llm == nil || sourceTip == "" || strings.HasPrefix(sourceTip, "-") {
		return fallback
	}
	cmd := exec.CommandContext(ctx, "git", "-C", w.record.Root, "diff", "--stat", sourceTip+"..HEAD")
	stat, err := cmd.Output()
	if err != nil || len(stat) == 0 {
		return fallback
	}
	if len(stat) > 4096 {
		stat = stat[:4096]
	}
	if msg := generateReintegrationMessage(ctx, llm, title, string(stat)); msg != "" {
		return msg
	}
	return fallback
}

func generateReintegrationMessage(parent context.Context, llm adkmodel.LLM, title, stat string) string {
	ctx, cancel := context.WithTimeout(routing.WithStatsOnlyRouting(parent), 30*time.Second)
	defer cancel()
	prompt := fmt.Sprintf("Write a git commit message (subject ≤72 chars, optional body) for a squash merge of this work. Session: %s. Changes:\n%s\nReply with the message only.", title, stat)
	req := &adkmodel.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText(prompt, genai.RoleUser)},
		Config:   &genai.GenerateContentConfig{Temperature: genai.Ptr(float32(0.2)), MaxOutputTokens: 300},
	}
	var raw strings.Builder
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return ""
		}
		if resp == nil || resp.Content == nil {
			continue
		}
		for _, part := range resp.Content.Parts {
			if part.Text != "" && !part.Thought {
				raw.WriteString(part.Text)
			}
		}
	}
	return cleanCommitMessage(raw.String())
}

// cleanCommitMessage strips code fences and caps the subject line.
func cleanCommitMessage(s string) string {
	lines := []string{}
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			continue
		}
		lines = append(lines, strings.TrimRight(line, " \t\r"))
	}
	msg := strings.TrimSpace(strings.Join(lines, "\n"))
	if msg == "" {
		return ""
	}
	subject, body, _ := strings.Cut(msg, "\n")
	subject = strings.Trim(strings.TrimSpace(subject), "\"'`")
	if r := []rune(subject); len(r) > 72 {
		subject = string(r[:72])
	}
	if subject == "" {
		return ""
	}
	if body = strings.TrimSpace(body); body != "" {
		return subject + "\n\n" + body
	}
	return subject
}

func (b *lazyCodeBackend) PrepareReintegration(ctx context.Context) (backend.ReintegrationStatus, error) {
	if inner, ok := b.inner.(backend.CodeReintegrationBackend); ok {
		return inner.PrepareReintegration(ctx)
	}
	return backend.ReintegrationStatus{}, fmt.Errorf("Code backend not opened")
}

func (b *lazyCodeBackend) FinishReintegration(ctx context.Context, allowStash bool, expectedSourceTip string) (backend.ReintegrationStatus, error) {
	if inner, ok := b.inner.(backend.CodeReintegrationBackend); ok {
		return inner.FinishReintegration(ctx, allowStash, expectedSourceTip)
	}
	return backend.ReintegrationStatus{}, fmt.Errorf("Code backend not opened")
}

func (b *lazyCodeBackend) CompleteReintegrationStashPop(ctx context.Context) (backend.ReintegrationStatus, error) {
	if inner, ok := b.inner.(backend.CodeReintegrationBackend); ok {
		return inner.CompleteReintegrationStashPop(ctx)
	}
	return backend.ReintegrationStatus{}, fmt.Errorf("Code backend not opened")
}
