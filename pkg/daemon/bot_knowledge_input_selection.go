package daemon

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/genai"
)

const (
	knowledgeCurrentEvents     = 128
	knowledgeCurrentBytes      = 128 * 1024
	knowledgeHomeEvents        = 24
	knowledgeHomeBytes         = 32 * 1024
	knowledgePriorBytes        = 64 * 1024
	knowledgePriorExcerptBytes = 256
	knowledgePriorFiles        = 64
)

// selectedKnowledgeInput never falls back to lifetime transcript hydration.
func selectedKnowledgeInput(ctx context.Context, ss store.SessionStore, b store.Bot, run store.BotRun, instructions string, files []store.BotKnowledgeFileSummary, fileErr error) store.BotKnowledgeExtractionInput {
	i := store.BotKnowledgeExtractionInput{SchemaVersion: 1, OwnerMessage: instructions}
	s := &store.BotKnowledgeInputSelection{Policy: store.BotKnowledgeSelectionCurrentRunRecentHomeV1, Version: 1}
	i.Selection = s
	s.CurrentRun.SessionID = run.SessionID.String()
	s.RecentHome.SessionID = b.HomeSessionID.String()
	i.PriorFiles, s.PriorFiles = selectKnowledgePriorFiles(files, fileErr == nil)
	reader, ok := ss.(store.BoundedTranscriptReader)
	if !ok {
		return i
	}
	after := int64(0)
	if run.SessionID == b.HomeSessionID {
		// Admission captured the row of the owner event, not a slice position.
		if run.HistoryCursor < 1 || run.UserEventID == "" {
			return i
		}
		after = run.HistoryCursor - 1
	}
	current, err := reader.ReadTranscriptPage(ctx, "astonish", b.OwnerID.String(), run.SessionID.String(), store.TranscriptPageRequest{After: after, Direction: store.TranscriptAscending, Limit: knowledgeCurrentEvents, MaxBytes: knowledgeCurrentBytes})
	if err != nil || current == nil {
		return i
	}
	s.CurrentRun = knowledgeTranscriptSelection(run.SessionID.String(), after, current, !current.HasMore && !current.ByteLimitReached, false)
	if after != 0 && (len(current.Events) == 0 || current.Events[0].Cursor != run.HistoryCursor || current.Events[0].Event == nil || current.Events[0].Event.ID != run.UserEventID) {
		s.CurrentRun.Complete = false
	}
	var homeThrough *int64
	if run.SessionID == b.HomeSessionID {
		v := after
		homeThrough = &v
	}
	home, err := reader.ReadTranscriptPage(ctx, "astonish", b.OwnerID.String(), b.HomeSessionID.String(), store.TranscriptPageRequest{Through: homeThrough, Direction: store.TranscriptDescending, Limit: knowledgeHomeEvents, MaxBytes: knowledgeHomeBytes})
	if err != nil || home == nil {
		return i
	}
	// Historical exhaustion is explicit omission, not incomplete current evidence.
	s.RecentHome = knowledgeTranscriptSelection(b.HomeSessionID.String(), 0, home, true, home.HasMore || home.ByteLimitReached)
	projection, tools, complete := projectKnowledgeCurrent(current.Events)
	i.Outcome.Tools = tools
	// Only historical text is context. Tool payloads occur once, in Outcome.Tools.
	history := make([]any, 0, len(home.Events))
	for _, row := range home.Events {
		if row.Event == nil || row.Event.Content == nil {
			continue
		}
		for _, p := range row.Event.Content.Parts {
			if p != nil && p.Text != "" {
				history = append(history, struct {
					Cursor int64  `json:"cursor"`
					Author string `json:"author"`
					Text   string `json:"text"`
				}{row.Cursor, row.Event.Author, p.Text})
			}
		}
	}
	raw, err := json.Marshal(struct {
		Current    any `json:"current"`
		RecentHome any `json:"recent_home"`
	}{projection, history})
	i.Conversation = string(raw)
	i.Complete = err == nil && complete && s.CurrentRun.Complete && s.PriorFiles.Complete
	return i
}

func knowledgeTranscriptSelection(id string, after int64, p *store.TranscriptPage, complete, omitted bool) store.BotKnowledgeTranscriptSelection {
	s := store.BotKnowledgeTranscriptSelection{SessionID: id, After: after, Through: p.Through, Count: len(p.Events), Complete: complete, OmittedBefore: omitted}
	if len(p.Events) > 0 {
		s.First = p.Events[0].Cursor
		s.Last = p.Events[len(p.Events)-1].Cursor
	}
	return s
}

func selectKnowledgePriorFiles(files []store.BotKnowledgeFileSummary, complete bool) ([]store.BotKnowledgeFileSummary, store.BotKnowledgePriorFileSelection) {
	return selectKnowledgePriorFilesForSource(files, complete, "")
}

func selectKnowledgePriorFilesForSource(files []store.BotKnowledgeFileSummary, complete bool, source string) ([]store.BotKnowledgeFileSummary, store.BotKnowledgePriorFileSelection) {
	s := store.BotKnowledgePriorFileSelection{Complete: complete && len(files) <= knowledgePriorFiles, FullContentPaths: []string{}, ExcerptPaths: []string{}}
	if len(files) > knowledgePriorFiles {
		return nil, s
	}
	out := append([]store.BotKnowledgeFileSummary{}, files...)
	isExplicitTarget := func(f store.BotKnowledgeFileSummary) bool {
		return source != "" && strings.Contains(source, f.Path)
	}
	score := func(f store.BotKnowledgeFileSummary) int {
		if isExplicitTarget(f) {
			return 1 << 20
		}
		n := 0
		text := strings.ToLower(f.Path + " " + f.Summary)
		seen := map[string]bool{}
		for _, term := range strings.FieldsFunc(strings.ToLower(source), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if len(term) >= 4 && !seen[term] {
				seen[term] = true
				if strings.Contains(text, term) {
					n++
				}
			}
		}
		return n
	}
	sort.Slice(out, func(a, b int) bool {
		sa, sb := score(out[a]), score(out[b])
		if sa != sb {
			return sa > sb
		}
		return out[a].Path < out[b].Path
	})
	remaining := knowledgePriorBytes
	for n := range out {
		f := &out[n]
		targetReserve := 0
		allReserve := 0
		for _, later := range out[n+1:] {
			allReserve += min(len(later.Summary), knowledgePriorExcerptBytes)
			if isExplicitTarget(later) {
				targetReserve += min(len(later.Summary), knowledgePriorExcerptBytes)
			}
		}
		reserve := allReserve
		if isExplicitTarget(*f) {
			reserve = targetReserve
		}
		if len(f.Summary) <= remaining-reserve {
			remaining -= len(f.Summary)
			s.FullContentPaths = append(s.FullContentPaths, f.Path)
			continue
		}
		laterCount := len(out) - n
		limit := min(len(f.Summary), knowledgePriorExcerptBytes, remaining)
		if remaining < allReserve+limit && laterCount > 1 {
			if remaining >= allReserve {
				limit = min(limit, remaining-allReserve)
			} else {
				limit = min(limit, remaining/laterCount)
			}
		}
		for limit > 0 && !utf8.ValidString(f.Summary[:limit]) {
			limit--
		}
		f.Summary = f.Summary[:limit]
		remaining -= limit
		s.ExcerptPaths = append(s.ExcerptPaths, f.Path)
	}
	return out, s
}

// Invocation + branch + call identity prevents cross-turn or delegated collisions.
// Ambiguous, missing and unsupported essential evidence makes the receipt Held.
func projectKnowledgeCurrent(rows []store.BotTranscriptEvent) (any, []store.BotKnowledgeToolEvidence, bool) {
	type item struct {
		Cursor     int64    `json:"cursor"`
		ID         string   `json:"id"`
		Invocation string   `json:"invocation"`
		Author     string   `json:"author"`
		Worker     string   `json:"worker,omitempty"`
		Dispatch   string   `json:"dispatch,omitempty"`
		Text       []string `json:"text,omitempty"`
		Tools      []string `json:"tools,omitempty"`
	}
	out := []item{}
	tools := []store.BotKnowledgeToolEvidence{}
	type key struct{ worker, dispatch, invocation, branch, call string }
	calls := map[key]int{}
	answered := map[key]bool{}
	complete := len(rows) <= knowledgeCurrentEvents
	inputBytes := 0
	seenEvents := map[string]bool{}
	for n, row := range rows {
		if n >= knowledgeCurrentEvents {
			break
		}
		e := row.Event
		if e == nil {
			complete = false
			continue
		}
		rawEvent, marshalErr := json.Marshal(e)
		inputBytes += len(rawEvent)
		if marshalErr != nil || inputBytes > knowledgeCurrentBytes {
			complete = false
			break
		}
		worker, dispatch := "", ""
		trace, present, decodeErr := store.DecodeBotPrivateWorkerTrace(e)
		if decodeErr != nil {
			complete = false
			continue
		}
		if present {
			if trace.Phase != store.BotPrivateWorkerEvent {
				continue
			}
			worker, dispatch = trace.WorkerID, trace.DispatchID
			e = trace.Event
		}
		if e.Content == nil {
			continue
		}
		// Exact repeated evidence is one observation, not a new invocation.
		innerRaw, _ := json.Marshal(e)
		identity := store.BotKnowledgeDigest([]string{worker, dispatch, string(innerRaw)})
		if seenEvents[identity] {
			continue
		}
		seenEvents[identity] = true
		it := item{Cursor: row.Cursor, ID: e.ID, Invocation: e.InvocationID, Author: e.Author, Worker: worker, Dispatch: dispatch}
		for _, p := range e.Content.Parts {
			if p == nil {
				complete = false
				continue
			}
			if p.Text != "" {
				it.Text = append(it.Text, p.Text)
			}
			if f := p.FunctionCall; f != nil {
				k := key{worker, dispatch, e.InvocationID, e.Branch, f.ID}
				if f.ID == "" || f.Name == "" {
					complete = false
					continue
				}
				args, err := json.Marshal(f.Args)
				if err != nil {
					complete = false
					continue
				}
				if idx, exists := calls[k]; exists {
					if tools[idx].Name != f.Name || tools[idx].Arguments != string(args) {
						complete = false
					}
					continue
				}
				id := store.BotKnowledgeDigest([]string{k.worker, k.dispatch, k.invocation, k.branch, k.call})
				calls[k] = len(tools)
				tools = append(tools, store.BotKnowledgeToolEvidence{ID: id, Name: f.Name, Arguments: string(args)})
				it.Tools = append(it.Tools, id)
			}
			if f := p.FunctionResponse; f != nil {
				k := key{worker, dispatch, e.InvocationID, e.Branch, f.ID}
				idx, exists := calls[k]
				if !exists || tools[idx].Name != f.Name {
					complete = false
					continue
				}
				result, err := json.Marshal(f.Response)
				if err != nil {
					complete = false
					continue
				}
				if answered[k] {
					if tools[idx].Result != string(result) {
						complete = false
					}
					continue
				}
				tools[idx].Result = string(result)
				answered[k] = true
				it.Tools = append(it.Tools, tools[idx].ID)
			}
			// A text/function-only clone exposes every unsupported part without depending
			// on SDK-specific binary fields. Thought metadata is not source evidence.
			supported := &genai.Part{Text: p.Text, FunctionCall: p.FunctionCall, FunctionResponse: p.FunctionResponse, Thought: p.Thought, ThoughtSignature: p.ThoughtSignature}
			raw, _ := json.Marshal(p)
			known, _ := json.Marshal(supported)
			if string(raw) != string(known) {
				complete = false
			}
		}
		out = append(out, it)
	}
	for k := range calls {
		if !answered[k] {
			complete = false
		}
	}
	data, _ := json.Marshal(struct {
		Rows  any
		Tools any
	}{out, tools})
	if len(data) > knowledgeCurrentBytes {
		return []item{}, nil, false
	}
	return out, tools, complete
}
