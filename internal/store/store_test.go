// PulseStore acceptance tests (plan section 4, "Acceptance"): writes survive
// restart, overlapping range queries, tail recovery, CRC detection,
// rotation and retention, second-writer rejection, and write failures.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"pulsemetrics/internal/model"
)

// t0 is a fixed base time for test batches.
var t0 = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

// testBatch builds a small batch for window seq with one counter "requests"
// and, for even seq, a gauge "temp".
func testBatch(seq int) *model.WindowBatch {
	sum := uint64(seq)
	b := &model.WindowBatch{
		SchemaVersion: model.SchemaVersion,
		ID:            fmt.Sprintf("sess-%d", seq),
		SessionID:     "sess",
		Sequence:      uint64(seq),
		StartUTC:      t0.Add(time.Duration(seq-1) * 10 * time.Second),
		EndUTC:        t0.Add(time.Duration(seq) * 10 * time.Second),
		Metrics:       []model.MetricSummary{{Name: "requests", Type: "counter", Count: 1, CounterSum: &sum}},
		Alerts:        []model.AlertTransition{},
	}
	if seq%2 == 0 {
		v := float64(seq)
		b.Metrics = append(b.Metrics, model.MetricSummary{Name: "temp", Type: "gauge", Count: 1, Last: &v})
	}
	return b
}

// openTest opens a store in dir with test-friendly limits.
func openTest(t *testing.T, dir string, tweak func(*Options)) *Store {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	opts := Options{Dir: dir, Retention: 24 * time.Hour, CapBytes: 256 << 20, Logf: t.Logf}
	if tweak != nil {
		tweak(&opts)
	}
	s, err := Open(opts)
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return s
}

// appendN writes batches first..last.
func appendN(t *testing.T, s *Store, first, last int) {
	// TEST — Attribute failures to the test that called this helper.
	t.Helper()
	for i := first; i <= last; i++ {
		if err := s.Append(testBatch(i)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}

// TestSurvivesRestart: everything appended is readable after reopening.
func TestSurvivesRestart(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 20)
	s.Close()

	s = openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	b, err := s.Get("sess-7")
	if err != nil || *b.Metrics[0].CounterSum != 7 {
		t.Fatalf("get after restart: %v %+v", err, b)
	}
	if st := s.Status(); st.Frames != 20 || st.State != "ok" {
		t.Errorf("status %+v", st)
	}
	if _, err := s.Get("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing id: %v", err)
	}
}

// TestScanRangesAndCursor: overlap filtering by name and time, and paging
// with a cursor returns every match exactly once in append order.
func TestScanRangesAndCursor(t *testing.T) {
	s := openTest(t, t.TempDir(), nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	appendN(t, s, 1, 30)

	// Windows 5..10 cover [40 s, 100 s]; a range [45 s, 95 s] overlaps 5..10.
	res, err := s.Scan(Filter{Name: "requests", From: t0.Add(45 * time.Second), To: t0.Add(95 * time.Second)})
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for _, r := range res.Records {
		seqs = append(seqs, r.Batch.Sequence)
	}
	if fmt.Sprint(seqs) != "[5 6 7 8 9 10]" {
		t.Errorf("overlap scan = %v", seqs)
	}

	// Name index: "temp" exists only in even windows.
	res, _ = s.Scan(Filter{Name: "temp"})
	if len(res.Records) != 15 {
		t.Errorf("temp records = %d, want 15", len(res.Records))
	}

	// Paging by 7 over 30 records.
	var all []uint64
	cursor := ""
	for page := 0; page < 10; page++ {
		res, err := s.Scan(Filter{Limit: 7, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Records {
			all = append(all, r.Batch.Sequence)
		}
		if res.Next == "" {
			break
		}
		cursor = res.Next
	}
	if len(all) != 30 || all[0] != 1 || all[29] != 30 {
		t.Errorf("paged %d records: %v", len(all), all)
	}
}

// TestRecoverTruncatedTail: a half-written last frame (crash during write)
// is cut back to the last good frame on restart, and logged.
func TestRecoverTruncatedTail(t *testing.T) {
	// ISOLATION — All deliberate damage is confined to a temporary store.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 5)
	seg := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()

	// Append the first 10 bytes of a valid frame: a torn write.
	f, _ := os.OpenFile(seg, os.O_APPEND|os.O_WRONLY, 0)
	f.Write(encodeFrame([]byte(`{"schema_version":1}`))[:10])
	f.Close()

	// RESTART — Rebuild the index from disk after the simulated torn write.
	s = openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	if st := s.Status(); st.Frames != 5 || len(st.Events) == 0 {
		t.Fatalf("after recovery: %+v", st)
	}
	appendN(t, s, 6, 6) // the store is writable again
}

// TestCompleteFinalFrameBadCRCIsQuarantined: a final frame whose bytes are
// all present but whose checksum is wrong is CORRUPTION, not an interrupted
// write. Recovery must keep an exact backup of the original file, cut only
// the bad frame, log it as corruption, keep every earlier frame, and stay
// writable after the restart.
func TestCompleteFinalFrameBadCRCIsQuarantined(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 3)
	seg := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()

	data, _ := os.ReadFile(seg)
	data[len(data)-6] ^= 0xFF // flip a payload byte in the last frame
	os.WriteFile(seg, data, 0o644)

	// REOPEN — A bad final checksum should preserve the earlier records.
	s = openTest(t, dir, nil)
	st := s.Status()
	if st.Frames != 2 {
		t.Errorf("frames after recovery = %d, want 2 (frames 1 and 2 are intact)", st.Frames)
	}
	if len(st.QuarantinedFiles) != 1 {
		t.Fatalf("quarantined files = %v, want exactly one backup", st.QuarantinedFiles)
	}
	// BACKUP — Verify that the quarantined bytes match the damaged segment.
	backup, err := os.ReadFile(st.QuarantinedFiles[0])
	if err != nil || string(backup) != string(data) {
		t.Errorf("backup must be a byte-for-byte copy of the corrupt segment (err %v)", err)
	}
	if !containsText(st.Events, "CORRUPTION") || containsText(st.Events, "interrupted write") {
		t.Errorf("events must report corruption, not an interrupted write: %v", st.Events)
	}
	if _, err := s.Get("sess-2"); err != nil {
		t.Errorf("earlier frame lost: %v", err)
	}
	appendN(t, s, 4, 4) // writable again
	s.Close()

	// A second restart loads cleanly: the backup file is ignored, nothing
	// new is quarantined, and the frame written after recovery survives.
	s = openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	st = s.Status()
	if st.Frames != 3 || len(st.QuarantinedFiles) != 0 {
		t.Errorf("after second restart: frames=%d quarantined=%v, want 3 and none", st.Frames, st.QuarantinedFiles)
	}
	if _, err := s.Get("sess-4"); err != nil {
		t.Errorf("frame written after recovery lost: %v", err)
	}
}

// TestImpossibleLengthAtTailIsCorruption: a damaged length field that claims
// a frame larger than the writer can ever produce is corruption, even though
// the claimed frame runs past EOF like an incomplete write would.
func TestImpossibleLengthAtTailIsCorruption(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 2)
	seg := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()

	f, _ := os.OpenFile(seg, os.O_APPEND|os.O_WRONLY, 0)
	f.Write([]byte{0xFF, 0xFF, 0xFF, 0x7F, 'x', 'y'}) // length ≈ 2 GiB
	f.Close()

	s = openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	st := s.Status()
	if st.Frames != 2 || len(st.QuarantinedFiles) != 1 || !containsText(st.Events, "CORRUPTION") {
		t.Errorf("want 2 frames, one quarantine, a CORRUPTION event; got %+v", st)
	}
}

// TestIncompleteTailIsNotQuarantined: an ordinary interrupted write is
// truncated and logged as such, with no corruption backup.
func TestIncompleteTailIsNotQuarantined(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 4)
	seg := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()

	full := encodeFrame([]byte(`{"schema_version":1}`))
	f, _ := os.OpenFile(seg, os.O_APPEND|os.O_WRONLY, 0)
	f.Write(full[:len(full)-1]) // every byte except the last CRC byte
	f.Close()

	s = openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	st := s.Status()
	if st.Frames != 4 || len(st.QuarantinedFiles) != 0 || !containsText(st.Events, "interrupted write") {
		t.Errorf("want 4 frames, no quarantine, an interrupted-write event; got %+v", st)
	}
}

// containsText reports whether any event contains sub.
func containsText(events []string, sub string) bool {
	for _, e := range events {
		if strings.Contains(e, sub) {
			return true
		}
	}
	return false
}

// TestBadCRCInMiddleFailsClosed: corruption that is not at the tail must
// stop startup with a diagnostic, never silently drop history.
func TestBadCRCInMiddleFailsClosed(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 3)
	seg := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()

	data, _ := os.ReadFile(seg)
	data[headerSize+lenSize+3] ^= 0xFF // inside the FIRST frame's payload
	os.WriteFile(seg, data, 0o644)

	_, err := Open(Options{Dir: dir, Retention: time.Hour, CapBytes: 1 << 30})
	// NEGATIVE — This case expects the operation to fail.
	if err == nil {
		t.Fatal("expected startup to fail on mid-segment corruption")
	}
	t.Logf("diagnostic: %v", err)
	// Failing closed must not modify the file: frames 2 and 3 are still there.
	after, _ := os.ReadFile(seg)
	if string(after) != string(data) {
		t.Error("segment was modified although startup failed closed")
	}
}

// TestCorruptOlderSegmentFailsClosed: damage in a sealed (non-newest)
// segment fails even at its tail.
func TestCorruptOlderSegmentFailsClosed(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	appendN(t, s, 1, 2)
	older := s.segmentPath(s.segments[len(s.segments)-1].id)
	s.Close()
	s = openTest(t, dir, nil) // creates a newer segment
	appendN(t, s, 3, 4)
	s.Close()

	data, _ := os.ReadFile(older)
	os.WriteFile(older, data[:len(data)-3], 0o644) // truncate the older one
	if _, err := Open(Options{Dir: dir, Retention: time.Hour, CapBytes: 1 << 30}); err == nil {
		t.Fatal("expected failure for a damaged sealed segment")
	}
}

// TestUnknownSchemaFailsClosed: a frame from a future schema is refused.
func TestUnknownSchemaFailsClosed(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	b := testBatch(1)
	b.SchemaVersion = 99
	if err := s.Append(b); err != nil {
		t.Fatal(err)
	}
	appendN(t, s, 2, 2)
	s.Close()
	if _, err := Open(Options{Dir: dir, Retention: time.Hour, CapBytes: 1 << 30}); err == nil {
		t.Fatal("expected failure for unknown schema")
	}
}

// TestRotationAndRetention: small segments rotate; the age rule removes old
// segments; the cap removes the oldest sealed ones; the active segment
// survives; queries keep working after deletions.
func TestRotationAndRetention(t *testing.T) {
	s := openTest(t, t.TempDir(), func(o *Options) { o.SegmentMaxBytes = 2000 })
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	appendN(t, s, 1, 60)
	st := s.Status()
	if st.Segments < 5 {
		t.Fatalf("expected rotation, got %d segments", st.Segments)
	}

	// Age: "now" is 24 h after window 30 ended, so segments wholly before
	// that are deleted.
	if err := s.EnforceRetention(t0.Add(300*time.Second + 24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	after := s.Status()
	if after.Segments >= st.Segments || after.DeletedSegments == 0 {
		t.Fatalf("age retention deleted nothing: %+v", after)
	}
	if _, err := s.Get("sess-60"); err != nil {
		t.Errorf("newest window lost: %v", err)
	}
	res, err := s.Scan(Filter{Name: "requests"})
	if err != nil || len(res.Records) != after.Frames {
		t.Errorf("scan after retention: %d records vs %d frames (%v)", len(res.Records), after.Frames, err)
	}

	// Cap: shrink it so only a little fits, and check oldest sealed go first.
	s.mu.Lock()
	s.opts.CapBytes = 3000
	s.mu.Unlock()
	if err := s.EnforceRetention(t0); err != nil && !errors.Is(err, ErrStorageFull) {
		t.Fatal(err)
	}
	if st := s.Status(); st.Bytes > 3000 && st.Segments > 1 {
		t.Errorf("cap not enforced: %+v", st)
	}
}

// TestStorageFullWhenOnlyActiveRemains: if the cap cannot be met without
// deleting the active segment, Append reports storage full.
func TestStorageFullWhenOnlyActiveRemains(t *testing.T) {
	s := openTest(t, t.TempDir(), func(o *Options) { o.CapBytes = 300 })
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	var err error
	for i := 1; i < 10 && err == nil; i++ {
		err = s.Append(testBatch(i))
	}
	if !errors.Is(err, ErrStorageFull) {
		t.Fatalf("expected ErrStorageFull, got %v", err)
	}
}

// TestSecondWriterRejected: a second Open on the same directory fails.
func TestSecondWriterRejected(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()
	s := openTest(t, dir, nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	if _, err := Open(Options{Dir: dir, Retention: time.Hour, CapBytes: 1 << 30}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open: %v, want ErrLocked", err)
	}
}

// TestWriteFailureDegrades: a failed write stops further writes; nothing is
// retried; committed data stays readable.
func TestWriteFailureDegrades(t *testing.T) {
	s := openTest(t, t.TempDir(), nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	appendN(t, s, 1, 2)
	s.opts.failWrite = func() error { return errors.New("simulated I/O error") }
	if err := s.Append(testBatch(3)); !errors.Is(err, ErrDegraded) {
		t.Fatalf("got %v", err)
	}
	s.opts.failWrite = nil
	if err := s.Append(testBatch(4)); !errors.Is(err, ErrDegraded) {
		t.Fatalf("writes must stay refused after a failure, got %v", err)
	}
	if st := s.Status(); st.State != "degraded" || st.Frames != 2 {
		t.Errorf("status %+v", st)
	}
	if _, err := s.Get("sess-2"); err != nil {
		t.Errorf("committed data unreadable: %v", err)
	}
}

// TestReadOnlyDirectory: opening a directory we cannot write reports an
// error instead of pretending to persist.
func TestReadOnlyDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced here (Windows or root)")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	os.Mkdir(dir, 0o555)
	if _, err := Open(Options{Dir: dir, Retention: time.Hour, CapBytes: 1 << 30}); err == nil {
		t.Fatal("expected an error for a read-only directory")
	}
}

// TestDuplicateIDRejected: the same window ID cannot be committed twice.
func TestDuplicateIDRejected(t *testing.T) {
	s := openTest(t, t.TempDir(), nil)
	// CLEANUP — Close s even when a later operation returns an error.
	defer s.Close()
	appendN(t, s, 1, 1)
	if err := s.Append(testBatch(1)); err == nil {
		t.Fatal("duplicate append accepted")
	}
}
