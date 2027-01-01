# Model health check

A manual procedure to find where Astonish makes work hard for models, using
three models of different strength on real, moderately complex tasks in Chat,
Bots and Code Cloud. You trigger it. A Code mode session runs it, investigates
and proposes one fix at a time; you review and merge.

The harness is `tests/modeleval` (design: `docs/architecture/testing.md`,
"Model comparison harness" and "Behavior evaluation").

## 1. Prepare

1. Start from `main` (or the branch under test) with a clean tree.
2. Rebuild so the daemon **and** the sandbox image run this code:
   `make dev-reinstall`. The run refuses to start when the sandbox image was
   built from other code than the running daemon, when the daemon was not
   restarted after a rebuild, or when the build stamps cannot be read (a
   stale image made an earlier measurement test old tools).
3. Check that the providers in `tests/modeleval/models.yaml` answer (the
   preflight does this; a VPN outage shows up here, not as model failures).

## 2. Measure

```bash
make model-eval-health            # REPS=3, compared with the accepted baseline if any
make model-eval-health REPS=1     # quick look only: never conclude from it
```

Several hours of paid calls. It temporarily switches your personal default
model for Bot and factory cells and always restores it.

The report (`.model-eval/<run>/report.md`) starts with:

- **Run health**: valid or INVALID, with the build stamps (HEAD, daemon
  binary, sandbox image) and every issue. An invalid run is not compared and
  its findings are not acted on. Causes: stale sandbox image or daemon,
  unreadable stamps or a skipped build check, interrupted run, a model with
  a third or more of its cells ending in `error` (daemon/provider/harness,
  never a model outcome).
- **Changes vs baseline**: a change counts only when the repetitions do not
  overlap and the medians differ by at least 10% (pass rate: by more than
  half). Cost (wall time, tokens, tool calls) uses passing repetitions
  only. Everything else is "within noise" or "inconclusive (single run)".
- **Service findings**, behavior cards, then the outcome and metric tables.

If the run is valid and is the new reference, accept it:

```bash
go run ./tests/modeleval -accept .model-eval/latest
```

## 3. Investigate (rules for the session)

These rules come from mistakes made in earlier rounds; follow them.

1. **Check the measurement before blaming the service.** Read the raw steps
   in `results.json` for the finding. Earlier "service flaws" were harness
   bugs (role calls counted twice) or counting bugs (a regex that flagged
   log reads as `cat` misuse).
2. **Find the root cause in code, with evidence.** Cite the file and line,
   and the session/step that shows it. No guessing.
3. **Test premises instead of reasoning about them.** A 20-line probe
   (for example running the real tool on a temp dir) beats an argument; a
   reviewer's "nohup jobs survive" turned out false when tested.
4. **Weigh cost against benefit.** Do not add a prompt rule to every turn of
   every role to save three calls; prefer fixing the tool result or
   description the model misread.
5. **One fix per PR.** Product and harness changes go in separate PRs.
   Never weaken a test to make it pass; replace a test that names the old
   contract with one that names the new one.
6. **Prove it.** Unit tests that fail before the fix, then `make
   dev-reinstall` and a rerun of only the affected scenarios with
   `REPS=3 BASELINE=accepted`, for example:
   `make model-eval MODELS=... SCENARIOS=factory-task-tracker REPS=3 VARIANT=<fix> BASELINE=accepted`.
   Put the before/after table and evidence session ids in the PR.
7. **Record it** in the working notes (`MODEL-EVAL-FIXES.md`, gitignored):
   one dated log line per investigation result, fix, run id and outcome.

## 4. Report to the user

A short ranked list: finding, surfaces affected (Chat, Code Cloud, Bots),
how many models hit it (the strong model too?), evidence, proposed fix and
its expected effect. Ask which to fix; do one at a time.
