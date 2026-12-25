package k8s

import (
	"context"
	"sync"
)

var executorLifecycleLocks sync.Map

func (b *K8sBackend) executorDeployment() string {
	if b.restConfig == nil {
		return ""
	}
	return b.restConfig.Host
}

// lockExecutor serializes compute lifecycle operations for one session in
// this deployment and namespace.
func (b *K8sBackend) lockExecutor(ctx context.Context, id string) (func(), error) {
	key := b.executorDeployment() + "|" + b.cfg.Namespace + "|" + id
	candidate := make(chan struct{}, 1)
	candidate <- struct{}{}
	value, _ := executorLifecycleLocks.LoadOrStore(key, candidate)
	token := value.(chan struct{})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-token:
		return func() { token <- struct{}{} }, nil
	}
}
