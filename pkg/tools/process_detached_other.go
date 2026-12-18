//go:build !unix

package tools

import "errors"

// DefaultDetachedRoot is where sandbox nodes keep detached process state.
const DefaultDetachedRoot = "/tmp/astonish-proc"

// EnableDetachedProcesses is a no-op where detached processes are unsupported.
func EnableDetachedProcesses(string) {}

type detachedProcs struct{}

var errDetachedUnsupported = errors.New("detached processes are not supported on this platform")

func detachedManager() *detachedProcs { return nil }

func (*detachedProcs) Start(string, string) (string, error) { return "", errDetachedUnsupported }
func (*detachedProcs) Read(string, int) (ProcessReadResult, error) {
	return ProcessReadResult{}, errDetachedUnsupported
}
func (*detachedProcs) Write(string, string) (ProcessWriteResult, error) {
	return ProcessWriteResult{}, errDetachedUnsupported
}
func (*detachedProcs) List(string) ProcessListResult { return ProcessListResult{} }
func (*detachedProcs) Kill(string) (ProcessKillResult, error) {
	return ProcessKillResult{}, errDetachedUnsupported
}
