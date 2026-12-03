package store

import (
	"context"
	"time"
)

// BotRunCandidateKind selects work, not public run history.
type BotRunCandidateKind string

const (
	BotRunCandidateDispatch     BotRunCandidateKind = "dispatch"
	BotRunCandidatePoll         BotRunCandidateKind = "poll"
	BotRunCandidateMaintenance  BotRunCandidateKind = "maintenance"
	BotRunCandidatePredecessors BotRunCandidateKind = "predecessors"
)

func (k BotRunCandidateKind) Valid() bool {
	switch k {
	case BotRunCandidateDispatch, BotRunCandidatePoll, BotRunCandidateMaintenance, BotRunCandidatePredecessors:
		return true
	}
	return false
}

type BotRunCandidateQuery struct {
	Kind BotRunCandidateKind
	Now  time.Time
	Page BotPage
}

// BotRunCandidateStore is optional. ListRuns remains the complete history API.
type BotRunCandidateStore interface {
	ListBotRunCandidates(context.Context, BotID, BotRunCandidateQuery) ([]BotRun, error)
}
