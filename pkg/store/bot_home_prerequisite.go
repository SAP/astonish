package store

import "context"

// BotHomePrerequisiteFailure is trusted preclaim evidence, not a tool operation.
// The snapshot binds the queued run/version/fence inspected before Home IO.
type BotHomePrerequisiteFailure struct {
	BotID         BotID
	RunID         RunID
	Version       int64
	Fence         int64
	StateSequence int64
	Definitive    bool
}

// BotHomePrerequisiteFailureStore records failed Home preparation without claiming
// a lease or changing Bot lifecycle, schedules, approvals or other runs.
type BotHomePrerequisiteFailureStore interface {
	RecordHomePrerequisiteFailure(context.Context, BotHomePrerequisiteFailure) (*BotRun, error)
}

const BotHomePrerequisiteMaxAttempts = 3
