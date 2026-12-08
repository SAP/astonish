package common

import "errors"

// ErrToolInvocationUnsettled means the dispatcher returned without joining the
// operation. A returned error with this cause cannot attest completed execution.
var ErrToolInvocationUnsettled = errors.New("tool invocation execution is unsettled")
