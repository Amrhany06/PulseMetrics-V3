# Member 02 · Ahmed Mohamed Refaat

## Sender and wire protocol

Proposed presentation and verification role, based on the supplied roster order. The source in Reference is existing team material. Use a full repository clone for execution. You are responsible for tracing this module and producing a genuine evidence note.

The client formats counters, gauges and durations, buffers lines and flushes datagrams. The parser checks names, number syntax and type. A mixed payload can yield both accepted observations and rejection reasons.

### Files to understand

The following paths are relative to the repository root and preserved under `Reference/`.

- `client/client.go`
- `cmd/pulse-send/main.go`
- `internal/protocol/format.go`
- `internal/protocol/parse.go`
- `internal/protocol/parse_test.go`
- `internal/protocol/types.go`

### Connections

Receiver 03 consumes the datagram. Aggregation 04 interprets its types. Shared project dependencies include go.mod, the program entry point and the complete source tree. Read shared files in the clone. Do not copy reference snapshots onto a newer checkout.

### Practical assignment

Trace one valid fixture line and one malformed line through the parser. Record the changes in parsed observations and rejection reasons.

1. Build and start the full project with the root README. Use a separate local demo directory.
2. Send the fixture once. Find requests after sealing. Run invalid once on an isolated demo and compare receiver totals before and after.
3. Run the focused check below. Use PowerShell from the repository root. For UI tests first activate the environment containing Streamlit and pytest.
4. Record the actual result, including failures or missing prerequisites. Identify the next module and explain one limitation.

```powershell
go test ./internal/protocol
```

Your only planned change is `docs/evidence/02-sender.md`. Use the corresponding template under Contribution. See GitHub_Instructions.md for exact steps. Be ready to point to one named function and one piece of live evidence. Do not imply authorship of supplied code.
