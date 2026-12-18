[Open the full bilingual study guide](PulseMetrics_Study_Guide.html) · Everyone is expected to know the whole project: study every chapter. Chapter 12 covers all ten parts and then yours. For VS Code links, set the folder containing go.mod in the guide. Use the annotated baseline to match these line numbers.

# 02 · Ahmed Mohamed Refaat

## Sender and Wire Protocol

Extract `02_Ahmed_Mohamed_Refaat.zip` outside the repository. Keep `Member_02` and `pulsemetrics-02` as siblings for the copy command in [GitHub instructions](GitHub_Instructions.md). Start from the full shared clone for execution. Reference contains the original study files.

Use Ctrl+P in the clone and enter the project-relative path with its line number. In the extracted package the links below open the matching files in Reference. If a preview ignores line anchors, press Ctrl+G and type the line.

## System connections

Receiver 03 consumes the datagram. Aggregation 04 interprets its types. Relevant screens include Dashboard, Explore Metrics, Settings.

## Verification

Trace one valid fixture line and one malformed line through the parser. Record the changes in parsed observations and rejection reasons.

Branch `member-02/sender` · [Worksheet](Contribution/docs/evidence/02-sender.md) · [Demonstration](Responsibility_Guide.md) · [Viva guide](Individual_Defense_Guide.pdf)

Submit only your own completed evidence at `docs/evidence/02-sender.md`. The supplied code is existing project material.

## Concepts

- **Mutex** — One caller at a time owns a critical section. Protect coupled values during updates and copies.
- **Synchronization** — Coordination controls ordering or shared access. Prevent conflicting updates and shutdown races.
- **Concurrency** — Multiple tasks can make progress over overlapping intervals. Keep producers, readers and the engine responsive.
- **Wire protocol** — A grammar defines how bytes represent a measurement. Keep senders and receivers consistent.
- **Error handling** — Failures are detected, classified and surfaced. Avoid treating lost, invalid or missing data as a successful measurement.
- **UDP sockets** — Datagrams carry discrete messages without delivery guarantees. Send compact metrics with no response round trip.
- **Interprocess communication** — Independent processes exchange data via an agreed protocol. Connect producers, the collector and the console without shared memory.
- **Processes** — An independently launched program has its own address space. Keep collection running when the sender or GUI exits.
- **Aggregation** — Multiple observations become one typed summary. Retain useful statistics without persisting every raw event.
- **Resource monitoring** — Periodic samples describe machine or process resource usage. Separate host load from application telemetry.
- **Memory management** — Limits, reuse and compact representations control memory use. Bound growth or measure allocation cost.
- **Distinct names and HyperTwoBits** — Cardinality estimates count unique keys in a stream. Reveal many new names even when registration is capped.
- **Time and windows** — An elapsed interval groups observations for a summary. Compute rates from actual duration and mark partial windows.
- **Producer-consumer pattern** — Producers hand work to a separate consumer. Give one engine ownership of mutable aggregation state.

## Questions

**Where did you use mutexes in the sender?**  
Mutex, Synchronization, Concurrency  
Send formats a line first, then locks while checking capacity, flushing and appending. Flush acquires the same lock before writing.  
[`Client.Send` · client/client.go:94](Reference/client/client.go#L94) (L80–117)  
[`Client` · client/client.go:34](Reference/client/client.go#L34) (L31–36)  
[`Client.Flush` · client/client.go:122](Reference/client/client.go#L122) (L120–125)  
[`Client.flushLocked` · client/client.go:136](Reference/client/client.go#L136) (L130–144)

**Where are invalid packets rejected?**  
Wire protocol, Error handling, UDP sockets, Interprocess communication  
An empty or oversized datagram is rejected as a whole. Otherwise each line is parsed separately so a valid neighbour can survive.  
[`ParseDatagram` · internal/protocol/parse.go:38](Reference/internal/protocol/parse.go#L38) (L35–74)  
[`ParseDatagram` · internal/protocol/parse.go:59](Reference/internal/protocol/parse.go#L59) (L35–74)  
[`parseLine` · internal/protocol/parse.go:107](Reference/internal/protocol/parse.go#L107) (L82–127)  
[`parseLine` · internal/protocol/parse.go:119](Reference/internal/protocol/parse.go#L119) (L82–127)

**Which process generates test traffic?**  
Processes, UDP sockets, Interprocess communication  
pulse-send selects fixture, workload, invalid or names mode. It sends to the configured address independently of the daemon.  
[`main` · cmd/pulse-send/main.go:40](Reference/cmd/pulse-send/main.go#L40) (L40–67)  
[`sendFixture` · cmd/pulse-send/main.go:74](Reference/cmd/pulse-send/main.go#L74) (L74–107)  
[`runWorkload` · cmd/pulse-send/main.go:119](Reference/cmd/pulse-send/main.go#L119) (L119–170)  
[`sendInvalid` · cmd/pulse-send/main.go:176](Reference/cmd/pulse-send/main.go#L176) (L176–209)  
[`sendNames` · cmd/pulse-send/main.go:217](Reference/cmd/pulse-send/main.go#L217) (L217–252)

**Why does the fixture show eight events?**  
Wire protocol, UDP sockets, Aggregation, Interprocess communication  
Three counter deltas of 1, 5 and 2 sum to eight when received once in one window. The same fixture sends three gauges and five timers.  
[`sendFixture` · cmd/pulse-send/main.go:85](Reference/cmd/pulse-send/main.go#L85) (L74–107)  
[`sendFixture` · cmd/pulse-send/main.go:91](Reference/cmd/pulse-send/main.go#L91) (L74–107)  
[`sendFixture` · cmd/pulse-send/main.go:97](Reference/cmd/pulse-send/main.go#L97) (L74–107)  
[`sendFixture` · cmd/pulse-send/main.go:102](Reference/cmd/pulse-send/main.go#L102) (L74–107)

**Is runtime.heap_alloc_mib host RAM?**  
Resource monitoring, Memory management, Processes  
The workload samples its own Go HeapAlloc after hashing. It sends that process heap value in MiB as a gauge.  
[`runWorkload` · cmd/pulse-send/main.go:153](Reference/cmd/pulse-send/main.go#L153) (L119–170)  
[`runWorkload` · cmd/pulse-send/main.go:144](Reference/cmd/pulse-send/main.go#L144) (L119–170)

**How can invalid input reach the parser?**  
UDP sockets, Error handling, Wire protocol, Interprocess communication  
Invalid mode writes raw datagrams directly so deliberately malformed examples bypass normal client formatting.  
[`sendInvalid` · cmd/pulse-send/main.go:178](Reference/cmd/pulse-send/main.go#L178) (L176–209)  
[`sendInvalid` · cmd/pulse-send/main.go:200](Reference/cmd/pulse-send/main.go#L200) (L176–209)  
[`ParseDatagram` · internal/protocol/parse.go:38](Reference/internal/protocol/parse.go#L38) (L35–74)

**How can we demonstrate a registry limit?**  
Distinct names and HyperTwoBits, UDP sockets, Interprocess communication  
Names mode emits numbered counters with repeats. The engine hashes each dequeued name before deciding whether a new slot is available.  
[`sendNames` · cmd/pulse-send/main.go:233](Reference/cmd/pulse-send/main.go#L233) (L217–252)

**How does a client prepare to send?**  
UDP sockets, Interprocess communication, Memory management  
Dial sets the UDP destination and allocates an initially empty buffer sized for the wire limit. A successful write cannot prove delivery.  
[`Dial` · client/client.go:43](Reference/client/client.go#L43) (L41–49)  
[`Client.flushLocked` · client/client.go:136](Reference/client/client.go#L136) (L130–144)

**What units does TimingSince send?**  
Time and windows, Wire protocol  
The client divides elapsed duration by a millisecond and passes the floating-point result to Timing.  
[`Client.TimingSince` · client/client.go:74](Reference/client/client.go#L74) (L72–75)  
[`Client.Timing` · client/client.go:66](Reference/client/client.go#L66) (L64–67)

**What prevents a line from being split?**  
Mutex, UDP sockets, Memory management, Wire protocol, Synchronization, Concurrency, Interprocess communication  
The client accounts for a newline and flushes the old buffer before the next line would cross the 1,400-byte limit.  
[`Client.Send` · client/client.go:105](Reference/client/client.go#L105) (L80–117)  
[`Client.Send` · client/client.go:115](Reference/client/client.go#L115) (L80–117)  
[`Client.Flush` · client/client.go:122](Reference/client/client.go#L122) (L120–125)

**What actually sends the buffered bytes?**  
UDP sockets, Mutex, Error handling, Interprocess communication, Synchronization, Concurrency  
The locked helper writes a nonempty buffer through the UDP connection. Flush takes the mutex and Close attempts a flush before closing.  
[`Client.flushLocked` · client/client.go:136](Reference/client/client.go#L136) (L130–144)  
[`Client.Flush` · client/client.go:122](Reference/client/client.go#L122) (L120–125)  
[`Client.Close` · client/client.go:150](Reference/client/client.go#L150) (L148–156)

**How is a valid wire line formed?**  
Wire protocol, Error handling  
AppendLine validates the name and number, appends a colon, the formatted value, a vertical bar and the type suffix.  
[`AppendLine` · internal/protocol/format.go:25](Reference/internal/protocol/format.go#L25) (L23–61)  
[`AppendLine` · internal/protocol/format.go:48](Reference/internal/protocol/format.go#L48) (L23–61)  
[`validateNumber` · internal/protocol/format.go:65](Reference/internal/protocol/format.go#L65) (L65–90)

**What makes a line malformed?**  
Wire protocol, Error handling  
The parser checks separators, name bytes, type and value. Numeric parsing rejects negative timers and counters with fractions.  
[`parseLine` · internal/protocol/parse.go:107](Reference/internal/protocol/parse.go#L107) (L82–127)  
[`validateName` · internal/protocol/parse.go:133](Reference/internal/protocol/parse.go#L133) (L133–148)  
[`parseType` · internal/protocol/parse.go:160](Reference/internal/protocol/parse.go#L160) (L160–171)  
[`parseValue` · internal/protocol/parse.go:200](Reference/internal/protocol/parse.go#L200) (L176–208)  
[`parseCounterDelta` · internal/protocol/parse.go:261](Reference/internal/protocol/parse.go#L261) (L256–274)  
[`parseMeasurement` · internal/protocol/parse.go:282](Reference/internal/protocol/parse.go#L282) (L279–287)

**What crosses the channel?**  
Wire protocol, Producer-consumer pattern, Concurrency  
An Observation carries the name, metric type and typed number. The monitor marks its own readings internal so external names cannot claim that status.  
[`Observation` · internal/protocol/types.go:83](Reference/internal/protocol/types.go#L83) (L83–104)

## Tests

**TestParseLineAccepts**  
Verification  
Check parse line accepts. Follow the setup and expected result in the test body.  
[`TestParseLineAccepts` · internal/protocol/parse_test.go:15](Reference/internal/protocol/parse_test.go#L15) (L15–44)

**TestParseLineRejects**  
Verification  
Check parse line rejects. Follow the setup and expected result in the test body.  
[`TestParseLineRejects` · internal/protocol/parse_test.go:48](Reference/internal/protocol/parse_test.go#L48) (L48–115)

**TestParseDatagramMixedLines**  
Verification  
Check parse datagram mixed lines. Follow the setup and expected result in the test body.  
[`TestParseDatagramMixedLines` · internal/protocol/parse_test.go:119](Reference/internal/protocol/parse_test.go#L119) (L119–139)

**TestParseDatagramWholeRejections**  
Verification  
Check parse datagram whole rejections. Follow the setup and expected result in the test body.  
[`TestParseDatagramWholeRejections` · internal/protocol/parse_test.go:143](Reference/internal/protocol/parse_test.go#L143) (L143–168)

**TestParseDatagramDoesNotAliasBuffer**  
Verification  
Check parse datagram does not alias buffer. Follow the setup and expected result in the test body.  
[`TestParseDatagramDoesNotAliasBuffer` · internal/protocol/parse_test.go:172](Reference/internal/protocol/parse_test.go#L172) (L172–179)

**TestAppendLineRoundTrip**  
Verification  
Check append line round trip. Follow the setup and expected result in the test body.  
[`TestAppendLineRoundTrip` · internal/protocol/parse_test.go:183](Reference/internal/protocol/parse_test.go#L183) (L183–206)

**TestAppendLineRejects**  
Verification  
Check append line rejects. Follow the setup and expected result in the test body.  
[`TestAppendLineRejects` · internal/protocol/parse_test.go:210](Reference/internal/protocol/parse_test.go#L210) (L210–231)

**TestReasonLabelsComplete**  
Verification  
Check reason labels complete. Follow the setup and expected result in the test body.  
[`TestReasonLabelsComplete` · internal/protocol/parse_test.go:235](Reference/internal/protocol/parse_test.go#L235) (L235–244)

**FuzzParseDatagram**  
Verification  
Check fuzz parse datagram. Follow the setup and expected result in the test body.  
[`FuzzParseDatagram` · internal/protocol/parse_test.go:249](Reference/internal/protocol/parse_test.go#L249) (L249–275)

## Assigned files and symbols

### [client/client.go](Reference/client/client.go)

[`Client` 31–36](Reference/client/client.go#L31-L36) · [`Dial` 41–49](Reference/client/client.go#L41-L49) · [`Client.Count` 52–55](Reference/client/client.go#L52-L55) · [`Client.Gauge` 58–61](Reference/client/client.go#L58-L61) · [`Client.Timing` 64–67](Reference/client/client.go#L64-L67) · [`Client.TimingSince` 72–75](Reference/client/client.go#L72-L75) · [`Client.Send` 80–117](Reference/client/client.go#L80-L117) · [`Client.Flush` 120–125](Reference/client/client.go#L120-L125) · [`Client.flushLocked` 130–144](Reference/client/client.go#L130-L144) · [`Client.Close` 148–156](Reference/client/client.go#L148-L156)

### [cmd/pulse-send/main.go](Reference/cmd/pulse-send/main.go)

[`main` 40–67](Reference/cmd/pulse-send/main.go#L40-L67) · [`sendFixture` 74–107](Reference/cmd/pulse-send/main.go#L74-L107) · [`runWorkload` 119–170](Reference/cmd/pulse-send/main.go#L119-L170) · [`sendInvalid` 176–209](Reference/cmd/pulse-send/main.go#L176-L209) · [`sendNames` 217–252](Reference/cmd/pulse-send/main.go#L217-L252)

### [internal/protocol/format.go](Reference/internal/protocol/format.go)

[`AppendLine` 23–61](Reference/internal/protocol/format.go#L23-L61) · [`validateNumber` 65–90](Reference/internal/protocol/format.go#L65-L90)

### [internal/protocol/parse.go](Reference/internal/protocol/parse.go)

[`ParseDatagram` 35–74](Reference/internal/protocol/parse.go#L35-L74) · [`parseLine` 82–127](Reference/internal/protocol/parse.go#L82-L127) · [`validateName` 133–148](Reference/internal/protocol/parse.go#L133-L148) · [`isNameByte` 151–156](Reference/internal/protocol/parse.go#L151-L156) · [`parseType` 160–171](Reference/internal/protocol/parse.go#L160-L171) · [`parseValue` 176–208](Reference/internal/protocol/parse.go#L176-L208) · [`scanDecimal` 215–248](Reference/internal/protocol/parse.go#L215-L248) · [`isDigit` 251–251](Reference/internal/protocol/parse.go#L251-L251) · [`parseCounterDelta` 256–274](Reference/internal/protocol/parse.go#L256-L274) · [`parseMeasurement` 279–287](Reference/internal/protocol/parse.go#L279-L287)

### [internal/protocol/parse_test.go](Reference/internal/protocol/parse_test.go)

[`TestParseLineAccepts` 15–44](Reference/internal/protocol/parse_test.go#L15-L44) · [`TestParseLineRejects` 48–115](Reference/internal/protocol/parse_test.go#L48-L115) · [`TestParseDatagramMixedLines` 119–139](Reference/internal/protocol/parse_test.go#L119-L139) · [`TestParseDatagramWholeRejections` 143–168](Reference/internal/protocol/parse_test.go#L143-L168) · [`TestParseDatagramDoesNotAliasBuffer` 172–179](Reference/internal/protocol/parse_test.go#L172-L179) · [`TestAppendLineRoundTrip` 183–206](Reference/internal/protocol/parse_test.go#L183-L206) · [`TestAppendLineRejects` 210–231](Reference/internal/protocol/parse_test.go#L210-L231) · [`TestReasonLabelsComplete` 235–244](Reference/internal/protocol/parse_test.go#L235-L244) · [`FuzzParseDatagram` 249–275](Reference/internal/protocol/parse_test.go#L249-L275)

### [internal/protocol/types.go](Reference/internal/protocol/types.go)

[`MetricType` 41–41](Reference/internal/protocol/types.go#L41-L41) · [`MetricType.String` 52–63](Reference/internal/protocol/types.go#L52-L63) · [`MetricType.wireSuffix` 67–78](Reference/internal/protocol/types.go#L67-L78) · [`Observation` 83–104](Reference/internal/protocol/types.go#L83-L104) · [`Reason` 108–108](Reference/internal/protocol/types.go#L108-L108) · [`Reason.String` 149–154](Reference/internal/protocol/types.go#L149-L154) · [`Rejection` 157–162](Reference/internal/protocol/types.go#L157-L162)
