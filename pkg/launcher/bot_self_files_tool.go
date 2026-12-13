package launcher

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

// botSelfTarget names exactly which Bot-owned file the Employee maintains.
// Typed constants keep model-supplied names from selecting arbitrary paths.
type botSelfTarget string

const (
	botSelfIdentity    botSelfTarget = "identity"
	botSelfMemoryNotes botSelfTarget = "memory_notes"
	botSelfReference   botSelfTarget = "reference"
)

const (
	botSelfReadMax      = 256 << 10
	botSelfNotesMax     = 16 << 10
	botSelfReferenceMax = 256 << 10
)

type botSelfArgs struct {
	Action         string        `json:"action"`
	Target         botSelfTarget `json:"target"`
	Name           string        `json:"name,omitempty"`
	Content        string        `json:"content,omitempty"`
	ExpectedSHA256 string        `json:"expected_sha256,omitempty"`
}

// botSelfResult deliberately has no "error" key: a rejected write is ordinary
// feedback the Employee acts on (Saved=false plus Problem and CurrentSHA256),
// never a tool failure that would end the owner's turn.
type botSelfResult struct {
	Path          string `json:"path"`
	Exists        bool   `json:"exists"`
	Saved         *bool  `json:"saved,omitempty"`
	Content       string `json:"content,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	CurrentSHA256 string `json:"current_sha256,omitempty"`
	Problem       string `json:"problem,omitempty"`
	Bytes         int64  `json:"bytes"`
}

func botSelfSlug(name string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	for strings.Contains(slug, "--") {
		slug = strings.ReplaceAll(slug, "--", "-")
	}
	if slug == "" || len(slug) > 64 {
		return "", store.ErrBotInvalid
	}
	return slug, nil
}

func botSelfPath(t botSelfTarget, name string) (string, error) {
	switch t {
	case botSelfIdentity:
		return string(bot.DocumentIdentity), nil
	case botSelfMemoryNotes:
		return string(bot.DocumentMemory), nil
	case botSelfReference:
		slug, err := botSelfSlug(name)
		if err != nil {
			return "", err
		}
		return "references/" + slug + ".md", nil
	}
	return "", store.ErrBotInvalid
}

type botSelfFiles struct {
	binding *botFactoryBinding
	scope   *BotChatScope
}

func (s *botSelfFiles) forbidden(c tool.Context) bool {
	b := s.binding
	return c == nil || b.workerOnly || b.researchOnly || b.req.Run.ControlOnly() || c.SessionID() != b.req.Run.SessionID.String() || (b.req.Run.TitleConfirmation != nil && b.req.Run.TitleConfirmation.State == store.BotTitleConfirmationNeedsQuestion)
}

func (s *botSelfFiles) readFile(c tool.Context, files store.BotFiles, path string) ([]byte, string, bool, error) {
	stream, err := files.Open(c, s.binding.req.Bot.ID, path, store.BotFileRange{Length: botSelfReadMax + 1})
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	if stream == nil || stream.ReadCloser == nil {
		return nil, "", false, store.ErrBotConflict
	}
	data, readErr := io.ReadAll(io.LimitReader(stream, botSelfReadMax+1))
	closeErr := stream.Close()
	if readErr != nil {
		return nil, "", false, readErr
	}
	if closeErr != nil {
		return nil, "", false, closeErr
	}
	if len(data) > botSelfReadMax || stream.Entry.Kind != store.BotFileRegular || int64(len(data)) != stream.Entry.SizeBytes {
		return nil, "", false, fmt.Errorf("%w: file too large for bot_self_update", store.ErrBotInvalid)
	}
	return data, fmt.Sprintf("%x", sha256.Sum256(data)), true, nil
}

// handle is the model-facing entry point. Content problems the Employee can
// fix itself (stale or missing expected_sha256, bad name, oversize content) come
// back as Saved=false feedback with the current digest, so the Employee retries
// or consolidates instead of the whole owner turn failing. Authority failures
// (forbidden binding, revoked lease, storage outage) remain real errors.
func (s *botSelfFiles) handle(c tool.Context, a botSelfArgs) (*botSelfResult, error) {
	got, err := s.run(c, a)
	if err == nil || a.Action != "write" || !(errors.Is(err, store.ErrBotConflict) || errors.Is(err, store.ErrBotInvalid)) || s.forbidden(c) {
		return got, err
	}
	path, pathErr := botSelfPath(a.Target, a.Name)
	if pathErr != nil {
		return botSelfRejected("", "", "target must be identity, memory_notes, or reference with a name of letters, digits or hyphens (at most 64)."), nil
	}
	files, filesErr := botLeaseFencedFiles(c, s.binding.req, s.scope)
	if filesErr != nil {
		return nil, err
	}
	_, current, exists, readErr := s.readFile(c, files, path)
	if readErr != nil {
		return nil, err
	}
	problem := fmt.Sprintf("Not saved: %v.", err)
	switch {
	case errors.Is(err, store.ErrBotConflict) && exists:
		problem = "Not saved: the file changed or expected_sha256 was missing or stale. Read it again (action read), merge your change into the current text, then write with expected_sha256 = current_sha256."
	case errors.Is(err, store.ErrBotConflict):
		problem = "Not saved: the file does not exist yet. Write again with an empty expected_sha256 to create it."
	}
	s.observe(c, "Own Bot file not saved: "+path, "", false)
	return botSelfRejected(path, current, problem), nil
}

func botSelfRejected(path, current, problem string) *botSelfResult {
	saved := false
	return &botSelfResult{Path: path, Exists: current != "", Saved: &saved, CurrentSHA256: current, Problem: problem}
}

func (s *botSelfFiles) run(c tool.Context, a botSelfArgs) (*botSelfResult, error) {
	if s.forbidden(c) {
		return nil, store.ErrBotForbidden
	}
	path, err := botSelfPath(a.Target, a.Name)
	if err != nil {
		return nil, err
	}
	files, err := botLeaseFencedFiles(c, s.binding.req, s.scope)
	if err != nil {
		return nil, err
	}
	id := s.binding.req.Bot.ID
	switch a.Action {
	case "read":
		data, digest, exists, err := s.readFile(c, files, path)
		if err != nil {
			return nil, err
		}
		content := string(data)
		if exists && a.Target == botSelfMemoryNotes {
			if content, _, err = bot.SplitMemoryNotes(content); err != nil {
				return nil, err
			}
		}
		s.observe(c, "Read own Bot file "+path, "", false)
		return &botSelfResult{Path: path, Exists: exists, Content: content, SHA256: digest, Bytes: int64(len(data))}, nil
	case "write":
	default:
		return nil, fmt.Errorf("%w: action must be read or write", store.ErrBotInvalid)
	}
	limit := botSelfNotesMax
	if a.Target == botSelfReference {
		limit = botSelfReferenceMax
	}
	if !utf8.ValidString(a.Content) || len(a.Content) > limit {
		return nil, fmt.Errorf("%w: content must be UTF-8 and at most %d bytes", store.ErrBotInvalid, limit)
	}
	if a.ExpectedSHA256 != "" && !validBotFileDigest(a.ExpectedSHA256) {
		return nil, store.ErrBotInvalid
	}
	body := a.Content
	if a.Target == botSelfMemoryNotes {
		data, digest, exists, err := s.readFile(c, files, path)
		if err != nil {
			return nil, err
		}
		if !exists || digest != a.ExpectedSHA256 {
			return nil, store.ErrBotConflict
		}
		_, block, err := bot.SplitMemoryNotes(string(data))
		if err != nil {
			return nil, err
		}
		body = bot.JoinMemoryNotes(a.Content, block)
		if len(body) > bot.BotMemoryBootstrapBytes {
			return nil, fmt.Errorf("%w: memory notes too large; consolidate", store.ErrBotInvalid)
		}
	}
	entry, err := files.Write(c, id, store.BotFileWrite{Path: path, Body: strings.NewReader(body), SizeBytes: int64(len(body)), CreateOnly: a.ExpectedSHA256 == "", ExpectedSHA256: a.ExpectedSHA256})
	if err != nil {
		return nil, err
	}
	if entry == nil || entry.Path != path {
		return nil, store.ErrBotConflict
	}
	s.observe(c, "Saved own Bot file "+path, entry.SHA256, true)
	return &botSelfResult{Path: path, Exists: true, SHA256: entry.SHA256, Bytes: entry.SizeBytes}, nil
}

func (s *botSelfFiles) observe(c tool.Context, summary, digest string, changed bool) {
	evidence := []store.BotEvidence{{Kind: store.BotEvidenceObservation, Summary: summary, Source: "retained-file-read://" + s.binding.req.Bot.ID.String() + "/" + c.FunctionCallID(), ObservedAt: time.Now().UTC(), ActorID: s.binding.req.Bot.OwnerID}}
	if changed {
		evidence[0].Source = "retained-file:sha256:" + digest
		bot.RecordToolOutcome(c, c.FunctionCallID(), bot.ToolOutcome{Verified: true, Changed: evidence})
		return
	}
	bot.RecordToolOutcome(c, c.FunctionCallID(), bot.ToolOutcome{Verified: true, Unchanged: evidence})
}

// botSelfFilesTool is the concrete composition-owned adapter; it rejects all
// non-Employee modes and accepts only the three Bot-owned file targets.
type botSelfFilesRunnable struct{ botRunnableTool }

func newBotSelfFilesTool(b *botFactoryBinding, scope *BotChatScope) (tool.Tool, error) {
	s := &botSelfFiles{binding: b, scope: scope}
	local, err := functiontool.New(functiontool.Config{Name: "bot_self_update", Description: "Read or update your own Bot files. action is read or write. target identity: IDENTITY.md (who you are, who you work for, how you handle things). target memory_notes: your notes in MEMORY.md (what you know, what you are working on, where outputs are); the automatic run index below them is preserved. target reference with name: a saved reference such as an owner-provided skill, stored at references/<name>.md. Writes require expected_sha256 from a prior read (empty only when creating); if a write returns saved=false, follow its problem text (usually: read again, merge, write with current_sha256). Plain text guidance, never permissions or approval."}, s.handle)
	if err != nil {
		return nil, err
	}
	return agent.NewBotSelfFilesTool(&botSelfFilesRunnable{botRunnableTool: local.(botRunnableTool)}, func(c tool.Context) (tool.Context, error) {
		if s.forbidden(c) {
			return nil, store.ErrBotForbidden
		}
		bound := b.bind(c)
		if err := b.check(bound); err != nil {
			return nil, err
		}
		return botBoundToolContext{Context: c, owner: bound}, nil
	})
}
