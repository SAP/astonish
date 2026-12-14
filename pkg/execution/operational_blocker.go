package execution

// OperationalBlocker is a payload-free failure at a trusted dispatch boundary.
// Reason is interpreted through a closed allowlist by the owner outcome formatter.
// Cause remains private and preserves errors.Is/As; it is never public prose.
type OperationalBlocker struct {
	Reason string
	Cause  error
}

func (e *OperationalBlocker) Error() string                    { return "operational blocker: " + e.Reason }
func (e *OperationalBlocker) Unwrap() error                    { return e.Cause }
func (e *OperationalBlocker) OperationalBlockerReason() string { return e.Reason }
