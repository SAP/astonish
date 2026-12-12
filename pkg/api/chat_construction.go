package api

import (
	"context"
	"sync"
)

// StudioChatLifecycle is optional: legacy Cleanup is not clean-release evidence.
type StudioChatLifecycle interface {
	Finish(context.Context, bool) error
}
type studioChatRunnerContextKey struct{}
type studioChatLifecycle struct {
	finish func(context.Context, bool) error
	once   sync.Once
	err    error
}

func (l *studioChatLifecycle) Finish(ctx context.Context, completed bool) error {
	l.once.Do(func() { l.err = l.finish(ctx, completed) })
	return l.err
}

var studioChatLifecycles sync.Map // *agent.ChatAgent -> *studioChatLifecycle

// BindStudioChatLifecycle connects the production factory to the transport-owned
// runner before dispatch. Direct factory callers can use runtime.Finish as well.
func BindStudioChatLifecycle(ctx context.Context, runtime *StudioChatRuntime, finish func(context.Context, bool) error) {
	l := &studioChatLifecycle{finish: finish}
	studioChatLifecycles.Store(runtime.ChatAgent, l)
	if runner, ok := ctx.Value(studioChatRunnerContextKey{}).(*ChatRunner); ok {
		runner.lifecycle = l
	}
}
func (r *StudioChatRuntime) Finish(ctx context.Context, completed bool) error {
	if r == nil {
		return nil
	}
	if value, ok := studioChatLifecycles.LoadAndDelete(r.ChatAgent); ok {
		return value.(*studioChatLifecycle).Finish(ctx, completed)
	}
	return nil
}

var _ StudioChatLifecycle = (*StudioChatRuntime)(nil)
