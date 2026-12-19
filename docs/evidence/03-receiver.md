# UDP receiver and queue — verification record

**Status** — Blank worksheet. Complete this with actual evidence before staging.

## Scope

Provide a before/after receiver table. Check parsed = queued + drops at rest and distinguish pre-socket loss from queue drops.

## Observations to supply

- Your name, date, operating system, relevant versions and baseline commit
- File and function traced, input and expected output
- Exact command or action performed, including `go test ./internal/receiver` where available
- Actual observed value with units, relevant window or benchmark ID, and the matching source
- Expected versus observed behavior, pass/fail or untested with reason
- Handoff to another module and one important limitation

## Rehearsal cue

Read /health before and after a single fixture. Compare datagram and observation deltas with the queue counters. Use Settings for rejection reasons.

Replace the worksheet prompts with your own evidence. Remove private paths and unrelated personal details. Do not commit synthetic results or the supplied reference files.
