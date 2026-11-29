# Synchronous mandate guard consolidation

`botFactoryBinding.check` (admission) and `checkDuringGeneration` (already
reserved generation) retain a fresh lease, run, mandate and isolation check on
every invocation. For an exact `*bot.MandateBudget` whose `Mandate` is the same
pointer as the request mandate, the guard calls `CheckGuard` instead of checking
the budget's mandate and then immediately checking that same mandate again.

`CheckGuard` uses typed `MandateGuardAdmission` / `MandateGuardInFlight` modes.
It checks the shared local meter, then performs one fresh durable mandate
verification at the old standalone mandate observation point. It returns the
exact checked mandate pointer only if both checks succeed. The guard consumes
that acknowledgement synchronously: no callback, I/O or mutation occurs between
the combined call and its local pointer comparison. It is not persisted in a
context, binding field, cache or proof object, and cannot authorize a subsequent
boundary. Concurrent revocation can always happen after an observation; this
change does not claim atomic authorization through provider or tool dispatch.

## Error and capacity semantics

The combined path observes the pure local meter before authority, but still
returns mandate errors in preference to meter errors, including when both fail.
This preserves the old `MandateBudget.Check` error precedence rather than
allowing an exhausted meter to hide revocation. Guard cancellation and lease
errors continue to precede budget/mandate checking. In-flight checks allow a
reservation exactly filling a ceiling; admission checks reject it. Invalid
modes and any failure return no acknowledgement.

The existing public `Check`, `CheckInFlight`, `ReserveTool`, `ReserveModel` and
`AuthorizeAction` remain unchanged, as does the `execution.RunBudget` interface.
Required checks around metadata reads, declaration processing, provider calls,
stream callbacks, tool authorization and durable reservations are not removed.
Generic budgets, wrappers (even wrappers exposing `CheckGuard`), custom guard
callbacks and pointer-mismatched mandate budgets use the original independent
budget and standalone mandate checks. Arbitrary optional-method implementations
cannot forge an acknowledgement.

## Regression coverage

- `TestBotGuardMandateSingleCheckAndFreshBoundary`: one verifier per matching
  admission/in-flight guard, with revocation between calls denying the next one.
  This test failed before the change with two verifications in each mode.
- `TestBotGuardMandateFallback`: generic, fake-capability, wrapped, mismatched and
  custom-callback fallbacks retain independent authority checks and cancellation.
- `TestMandateGuardModesAndFailureAcknowledgement`: exact-ceiling modes,
  revocation-over-meter precedence, cancellation, invalid mode, and nil proof on
  every failure.
