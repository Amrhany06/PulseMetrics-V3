// Package store is PulseStore: a specialised, append-only, file-backed
// time-series store for sealed window batches, written from scratch with Go
// file I/O, JSON encoding and CRC-32 checksums. It is not a relational or
// general-purpose database.
//
// Pipeline position: the engine's OnSeal hook calls Append once per window;
// HTTP handlers call Get and Scan to read history.
//
// Concurrency: one RWMutex (mu) protects every field below it. Append and
// retention take the write lock; reads take the read lock, so many readers
// can run together but never while a write or deletion is in progress. Files
// are opened per read, under the read lock, so retention (write lock) can
// never delete a file a reader is using.
//
// Durability boundary: Append returns nil only after the complete frame was
// written and file.Sync() succeeded. Index entries are published only after
// that. On an uncertain failure the store stops accepting writes (degraded)
// and never retries the same frame, so a frame can never appear twice.
package store

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"pulsemetrics/internal/model"
)

// Default limits (plan section 4).
const (
	DefaultSegmentMaxBytes = 8 << 20   // rotate at 8 MiB
	DefaultMaxPayload      = 1 << 20   // 1 MiB per frame
	DefaultMaxFrames       = 2_000_000 // index bound, independent of the disk cap
	MaxQueryRecords        = 1000
	lockFileName           = "LOCK"
	segmentPrefix          = "seg-"
	segmentSuffix          = ".pmx"
)

// Errors callers may test with errors.Is.
var (
	ErrDegraded    = errors.New("store degraded after a write failure; restart to recover")
	ErrStorageFull = errors.New("storage cap reached and no sealed segment can be deleted")
	ErrLocked      = errors.New("data directory is in use by another PulseMetrics instance")
	ErrNotFound    = errors.New("record not found")
	ErrClosed      = errors.New("store closed")
)

// Options configures Open.
type Options struct {
	Dir             string
	SegmentMaxBytes int64
	MaxPayload      int
	MaxFrames       int
	Retention       time.Duration
	CapBytes        int64
	// Logf receives recovery and retention events. May be nil.
	Logf func(format string, args ...any)
	// failWrite, when set (tests only), is called instead of the real file
	// write to simulate an I/O error.
	failWrite func() error
}

// segment describes one file. The last element of Store.segments is active.
type segment struct {
	id     uint64
	path   string
	size   int64
	day    string    // UTC date "2006-01-02" of the segment's creation
	maxEnd time.Time // latest EndUTC of any frame in it (zero if empty)
	frames int
}

// frameRef locates one committed frame. Refs are kept in append order in
// Store.frames; number is the ref's global position, which never changes
// while the process runs (retention only removes from the front).
type frameRef struct {
	seg        uint64
	off        int64  // offset of the length prefix in the segment file
	payloadLen uint32 // bytes of JSON
	start, end time.Time
	id         string
	hasAlerts  bool
}

// Store is an open PulseStore directory.
type Store struct {
	opts Options
	lock *os.File // holds the OS lock for the lifetime of the store

	mu       sync.RWMutex
	closed   bool
	degraded error // non-nil once a write failed: the reason

	segments []segment
	active   *os.File

	// Index. frames[i] has global number base+i.
	frames  []frameRef
	base    uint64
	byName  map[string][]uint64 // metric name -> frame numbers, ascending
	alerts  []uint64            // frames with alert transitions
	byID    map[string]uint64   // window ID -> frame number
	total   int64               // bytes of all segment files
	lastID  string              // last committed window ID
	events  []string            // recovery / retention log, most recent last
	deleted int                 // segments removed by retention
	// quarantined lists backup copies of segments whose tail was found
	// corrupt at startup (see quarantineTail). Shown in Status so the
	// operator can see that corruption, not a crash, was repaired.
	quarantined []string
}

// Open locks dir, validates and scans every existing segment, rebuilds the
// in-memory index, and starts a fresh active segment.
func Open(opts Options) (*Store, error) {
	if opts.SegmentMaxBytes == 0 {
		opts.SegmentMaxBytes = DefaultSegmentMaxBytes
	}
	if opts.MaxPayload == 0 {
		opts.MaxPayload = DefaultMaxPayload
	}
	// MEMORY — Limit the number of index entries separately from disk usage.
	if opts.MaxFrames == 0 {
		opts.MaxFrames = DefaultMaxFrames
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Retention <= 0 || opts.CapBytes <= 0 {
		return nil, errors.New("store: retention and cap must be positive")
	}

	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("store: create %s: %w", opts.Dir, err)
	}

	// Take the exclusive lock before reading or writing anything else.
	// LOCK — Open a shared lock file so separate processes compete for one resource.
	lf, err := os.OpenFile(filepath.Join(opts.Dir, lockFileName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("store: open lock file: %w", err)
	}
	// OWNER — Refuse a second writer before scanning or changing any segments.
	if err := lockFile(lf); err != nil {
		lf.Close()
		return nil, fmt.Errorf("%w (%v)", ErrLocked, err)
	}

	s := &Store{
		opts:   opts,
		lock:   lf,
		byName: make(map[string][]uint64),
		byID:   make(map[string]uint64),
	}
	// RECOVER — Rebuild in-memory locations from the persisted frames.
	if err := s.recover(); err != nil {
		lf.Close()
		return nil, err
	}
	// APPEND — Begin a fresh segment after old files pass recovery checks.
	if err := s.openNewSegment(time.Now().UTC()); err != nil {
		lf.Close()
		return nil, err
	}
	return s, nil
}

// logEvent records a recovery or retention event (bounded to 100 entries).
func (s *Store) logEvent(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.opts.Logf("pulsestore: %s", msg)
	// LOG — Keep recent human-readable events for the Settings page.
	s.events = append(s.events, time.Now().UTC().Format(time.RFC3339)+" "+msg)
	if len(s.events) > 100 {
		s.events = s.events[len(s.events)-100:]
	}
}

// segmentPath returns the file path for segment id, e.g. seg-00000042.pmx.
func (s *Store) segmentPath(id uint64) string {
	return filepath.Join(s.opts.Dir, fmt.Sprintf("%s%08d%s", segmentPrefix, id, segmentSuffix))
}

// listSegmentIDs returns existing segment IDs in ascending order.
func (s *Store) listSegmentIDs() ([]uint64, error) {
	// LIST — Discover segment files in the configured store directory.
	entries, err := os.ReadDir(s.opts.Dir)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, segmentPrefix) || !strings.HasSuffix(name, segmentSuffix) {
			continue
		}
		num := strings.TrimSuffix(strings.TrimPrefix(name, segmentPrefix), segmentSuffix)
		id, err := strconv.ParseUint(num, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("store: unexpected file %s in data directory", name)
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// recover scans every segment in order (plan section 4, "Write, query and
// recovery"). It distinguishes two kinds of damage:
//
//   - INCOMPLETE tail: the last frame's bytes run past the end of the file.
//     That is exactly what an interrupted write (crash, power loss) leaves
//     behind, because Append writes one frame at a time at the end of the
//     newest segment. Only the newest segment can be mid-write, so only there
//     is the partial frame cut away (truncateTail) and logged.
//   - CORRUPT data: a frame that is complete (all its bytes are present) but
//     whose CRC does not match, or whose length field is impossible. This is
//     not what an interrupted write produces; the bytes changed after they
//     were written. If it is the very last frame of the newest segment, the
//     whole original file is first copied to a ".corrupt" backup, then the
//     bad frame is cut away (quarantineTail), so the daemon can start
//     without destroying the evidence. Anywhere else (mid-file, or any damage
//     in an older segment) startup fails closed with the file and offset,
//     because removing it would delete valid history after it.
//
// Unknown schema versions and duplicate window IDs also fail closed.
func (s *Store) recover() error {
	ids, err := s.listSegmentIDs()
	if err != nil {
		return fmt.Errorf("store: list segments: %w", err)
	}
	for i, id := range ids {
		newest := i == len(ids)-1
		// ORDER — Only the last segment can contain an interrupted append.
		if err := s.scanSegment(id, newest); err != nil {
			return err
		}
	}
	return nil
}

// scanSegment validates one segment and indexes its frames.
func (s *Store) scanSegment(id uint64, newest bool) error {
	path := s.segmentPath(id)
	// SCAN — Read one bounded segment at a time and walk its byte offsets.
	data, err := os.ReadFile(path) // segments are ≤ ~9 MiB, so reading whole is fine
	if err != nil {
		return fmt.Errorf("store: read %s: %w", path, err)
	}

	if len(data) < headerSize {
		if !newest {
			return fmt.Errorf("store: %s: truncated header in a sealed segment", path)
		}
		// The crash happened while creating the file: it holds no frames.
		// REPAIR — A partial newest header cannot contain any valid frame.
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("store: remove torn segment %s: %w", path, err)
		}
		s.logEvent("recovery: removed segment %d with an incomplete header (%d bytes, no frames)", id, len(data))
		return nil
	}
	if err := checkHeader(data); err != nil {
		return fmt.Errorf("store: %s: %w", path, err)
	}

	seg := segment{id: id, path: path, size: int64(len(data))}
	if info, err := os.Stat(path); err == nil {
		seg.day = info.ModTime().UTC().Format("2006-01-02")
	}

	off := int64(headerSize)
	for off < int64(len(data)) {
		rest := int64(len(data)) - off

		// Step 1: read the length prefix (if all 4 bytes are present).
		if rest < lenSize {
			if !newest {
				return fmt.Errorf("store: %s offset %d: incomplete frame in a sealed segment", path, off)
			}
			// TORN — The last length prefix itself was interrupted.
			return s.truncateTail(&seg, off, "incomplete frame (length prefix cut short)")
		}
		n := int64(binary.LittleEndian.Uint32(data[off:]))

		// Step 2: a length the writer could never have produced means the
		// length field itself is damaged. That is corruption, even if the
		// claimed frame would run past the end of the file.
		if n > int64(s.opts.MaxPayload) {
			// INVALID — A writer cannot produce a frame above its configured limit.
			reason := fmt.Sprintf("length field %d exceeds the %d-byte frame limit", n, s.opts.MaxPayload)
			if newest && rest < lenSize+n+crcSize {
				return s.quarantineTail(&seg, data, off, reason)
			}
			return fmt.Errorf("store: %s offset %d: %s (corruption); refusing to start", path, off, reason)
		}

		// Step 3: are all bytes of the frame present? If not, the last write
		// was interrupted.
		// SIZE — A complete frame needs the prefix, JSON bytes and trailing checksum.
		if rest < lenSize+n+crcSize {
			if !newest {
				return fmt.Errorf("store: %s offset %d: incomplete frame in a sealed segment", path, off)
			}
			// REPAIR — Preserve every complete frame before this unfinished write.
			return s.truncateTail(&seg, off, "incomplete frame (interrupted write)")
		}

		// Step 4: the frame is complete, so its checksum must match.
		frame := data[off : off+lenSize+n+crcSize]
		// CRC — Recompute the checksum before trusting the JSON payload.
		if !frameCRCValid(frame) {
			// POSITION — A damaged middle frame cannot be removed as a tail.
			endsAtEOF := off+int64(len(frame)) == int64(len(data))
			if newest && endsAtEOF {
				// BACKUP — Keep evidence of a complete but damaged final frame.
				return s.quarantineTail(&seg, data, off, "checksum mismatch on a complete final frame")
			}
			return fmt.Errorf("store: %s offset %d: checksum mismatch (corruption); refusing to start", path, off)
		}

		var b model.WindowBatch
		// DECODE — An intact checksum alone cannot prove the payload is usable.
		if err := json.Unmarshal(frame[lenSize:lenSize+n], &b); err != nil {
			return fmt.Errorf("store: %s offset %d: undecodable payload: %w", path, off, err)
		}
		// SCHEMA — Refuse data this version cannot interpret.
		if b.SchemaVersion != model.SchemaVersion {
			return fmt.Errorf("store: %s offset %d: unknown schema version %d", path, off, b.SchemaVersion)
		}
		// UNIQUE — Never let one window ID silently replace another.
		if _, dup := s.byID[b.ID]; dup {
			return fmt.Errorf("store: %s offset %d: duplicate window ID %s", path, off, b.ID)
		}
		// INDEX — Only validated frames become visible to readers.
		s.index(&seg, off, uint32(n), &b)
		off += int64(len(frame))
	}
	s.segments = append(s.segments, seg)
	s.total += seg.size
	return nil
}

// truncateTail cuts the newest segment back to the last verified frame
// boundary and records the event. Then the segment is registered as usual.
func (s *Store) truncateTail(seg *segment, off int64, why string) error {
	// TRUNCATE — Keep bytes before the first incomplete frame.
	if err := os.Truncate(seg.path, off); err != nil {
		return fmt.Errorf("store: truncate %s: %w", seg.path, err)
	}
	s.logEvent("recovery: segment %d truncated from %d to %d bytes: %s", seg.id, seg.size, off, why)
	seg.size = off
	s.segments = append(s.segments, *seg)
	s.total += seg.size
	return nil
}

// quarantineTail handles a corrupt (not merely incomplete) last frame of the
// newest segment. It first writes an exact copy of the segment as it was on
// disk to "<segment>.corrupt-<timestamp>", then truncates the live segment
// to the last verified frame. Every frame before off was verified, so no
// valid history is lost, and the damaged bytes stay available for
// inspection. If the backup cannot be written, startup fails instead of
// deleting anything. Backup files do not end in ".pmx", so the next startup
// ignores them.
func (s *Store) quarantineTail(seg *segment, original []byte, off int64, why string) error {
	// EVIDENCE — Preserve the damaged original under a timestamped backup name.
	backup := fmt.Sprintf("%s.corrupt-%s", seg.path, time.Now().UTC().Format("20060102T150405Z"))
	if err := os.WriteFile(backup, original, 0o644); err != nil {
		return fmt.Errorf("store: %s offset %d: %s; could not save a backup (%v), refusing to start", seg.path, off, why, err)
	}
	// ORDER — Cut the bad tail only after the backup write succeeds.
	if err := os.Truncate(seg.path, off); err != nil {
		return fmt.Errorf("store: truncate %s: %w", seg.path, err)
	}
	s.quarantined = append(s.quarantined, backup)
	s.logEvent("CORRUPTION: segment %d offset %d: %s; original saved as %s; segment truncated from %d to %d bytes",
		seg.id, off, why, filepath.Base(backup), seg.size, off)
	seg.size = off
	s.segments = append(s.segments, *seg)
	s.total += seg.size
	return nil
}

// index adds one committed frame to the in-memory index. Caller holds mu
// (or is in Open, before the store is shared).
func (s *Store) index(seg *segment, off int64, payloadLen uint32, b *model.WindowBatch) {
	// NUMBER — The base accounts for older frames removed by retention.
	num := s.base + uint64(len(s.frames))
	// REFERENCE — Store the byte location so queries can read the payload later.
	s.frames = append(s.frames, frameRef{
		seg: seg.id, off: off, payloadLen: payloadLen,
		start: b.StartUTC, end: b.EndUTC, id: b.ID, hasAlerts: len(b.Alerts) > 0,
	})
	for _, m := range b.Metrics {
		s.byName[m.Name] = append(s.byName[m.Name], num)
	}
	if len(b.Alerts) > 0 {
		s.alerts = append(s.alerts, num)
	}
	s.byID[b.ID] = num
	s.lastID = b.ID
	seg.frames++
	if b.EndUTC.After(seg.maxEnd) {
		seg.maxEnd = b.EndUTC
	}
}

// openNewSegment creates the next segment file with a synced header and
// makes it active. The file is created with O_EXCL so an existing file is
// never overwritten.
func (s *Store) openNewSegment(now time.Time) error {
	var id uint64 = 1
	// ROTATE — Use an ID above the last known segment.
	if len(s.segments) > 0 {
		id = s.segments[len(s.segments)-1].id + 1
	}
	path := s.segmentPath(id)
	// CREATE — Exclusive creation prevents overwriting an existing segment.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("store: create segment: %w", err)
	}
	// HEADER — Identify the file format before appending any records.
	if _, err := f.Write(encodeHeader()); err != nil {
		f.Close()
		return fmt.Errorf("store: write header: %w", err)
	}
	// SYNC — Request a durable header before accepting frames.
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("store: sync header: %w", err)
	}
	// DIRECTORY — Sync the directory where supported and log any failure.
	if err := syncDir(s.opts.Dir); err != nil {
		s.opts.Logf("pulsestore: directory sync failed (continuing): %v", err)
	}
	s.active = f
	s.segments = append(s.segments, segment{id: id, path: path, size: headerSize, day: now.Format("2006-01-02")})
	s.total += headerSize
	return nil
}

// Append durably stores one batch. See the package comment for the
// durability boundary and failure behaviour.
func (s *Store) Append(b *model.WindowBatch) error {
	// Encode outside the lock: it only reads the immutable batch.
	payload, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("store: encode batch: %w", err)
	}
	if len(payload) > s.opts.MaxPayload {
		return fmt.Errorf("store: batch %s is %d bytes, above the %d-byte frame limit", b.ID, len(payload), s.opts.MaxPayload)
	}
	// FRAME — Combine byte length, serialized payload and checksum.
	frame := encodeFrame(payload)

	// LOCK — Keep the active file and all associated indexes consistent.
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return ErrClosed
	case s.degraded != nil:
		return ErrDegraded
	}
	if _, dup := s.byID[b.ID]; dup {
		return fmt.Errorf("store: duplicate window ID %s", b.ID)
	}

	// Rotate on size or UTC day change, but never leave an empty active file.
	act := &s.segments[len(s.segments)-1]
	day := b.EndUTC.UTC().Format("2006-01-02")
	// ROTATE — Switch nonempty segments on size or UTC day boundaries.
	if act.frames > 0 && (act.size+int64(len(frame)) > s.opts.SegmentMaxBytes || day != act.day) {
		if err := s.rotate(b.EndUTC.UTC()); err != nil {
			s.degraded = err
			return err
		}
		act = &s.segments[len(s.segments)-1]
	}

	// Make room under the disk cap and the index bound first.
	// SPACE — Reserve room before writing bytes that cannot be indexed.
	if err := s.makeRoom(int64(len(frame))); err != nil {
		return err
	}

	// Write the whole frame in one call, then sync.
	var werr error
	if s.opts.failWrite != nil {
		werr = s.opts.failWrite()
	} else {
		var n int
		// APPEND — Write the complete frame to the current segment.
		n, werr = s.active.Write(frame)
		// SHORT — A partial byte count is a failure even without an OS error.
		if werr == nil && n != len(frame) {
			werr = fmt.Errorf("short write: %d of %d bytes", n, len(frame))
		}
	}
	if werr == nil {
		// SYNC — Check the flush result before exposing the record through the index.
		werr = s.active.Sync()
	}
	if werr != nil {
		// We cannot know how much reached the disk. Stop writing; the next
		// Open will truncate any partial frame. Never retry this frame.
		// DEGRADED — Block later appends until startup recovery resolves the tail.
		s.degraded = fmt.Errorf("write failed for window %s: %w", b.ID, werr)
		s.logEvent("degraded: %v", s.degraded)
		return fmt.Errorf("%w: %v", ErrDegraded, werr)
	}

	// Committed: now publish to the index.
	off := act.size
	// COMMIT — Update disk accounting and publish the frame location.
	act.size += int64(len(frame))
	s.total += int64(len(frame))
	s.index(act, off, uint32(len(payload)), b)
	return nil
}

// rotate syncs and closes the active segment and opens the next one.
func (s *Store) rotate(now time.Time) error {
	// FLUSH — Sync before giving up the old segment handle.
	if err := s.active.Sync(); err != nil {
		return fmt.Errorf("store: sync before rotation: %w", err)
	}
	if err := s.active.Close(); err != nil {
		return fmt.Errorf("store: close before rotation: %w", err)
	}
	return s.openNewSegment(now)
}

// Close syncs and closes the active segment and releases the lock.
func (s *Store) Close() error {
	// LOCK — Serialize shutdown with writers, readers and retention.
	s.mu.Lock()
	defer s.mu.Unlock()
	// REPEAT — Closing a store twice should be harmless.
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	if s.active != nil {
		// CLEANUP — Collect both sync and close errors.
		err = errors.Join(s.active.Sync(), s.active.Close())
	}
	// UNLOCK — Closing the lock handle allows another daemon to start.
	return errors.Join(err, s.lock.Close())
}

// Status is a read-only summary for /health and the Settings page.
type Status struct {
	State           string     `json:"state"` // "ok", "degraded", "storage_full" or "closed"
	Reason          string     `json:"reason"`
	Bytes           int64      `json:"bytes"`
	CapBytes        int64      `json:"cap_bytes"`
	Segments        int        `json:"segments"`
	Frames          int        `json:"frames"`
	OldestStartUTC  *time.Time `json:"oldest_retained_utc"`
	NewestEndUTC    *time.Time `json:"newest_end_utc"`
	LastCommittedID string     `json:"last_committed_id"`
	RetentionHours  float64    `json:"retention_hours"`
	DeletedSegments int        `json:"deleted_segments"`
	Events          []string   `json:"events"`
	// QuarantinedFiles are backups of segments whose final frame was found
	// corrupt at startup (empty when none).
	QuarantinedFiles []string `json:"quarantined_files"`
}

// Status returns the current store status.
func (s *Store) Status() Status {
	// READ — Keep file and index counters consistent while copying status.
	s.mu.RLock()
	defer s.mu.RUnlock()
	st := Status{
		State: "ok", Bytes: s.total, CapBytes: s.opts.CapBytes, Segments: len(s.segments),
		Frames: len(s.frames), LastCommittedID: s.lastID, RetentionHours: s.opts.Retention.Hours(),
		DeletedSegments: s.deleted, Events: append([]string(nil), s.events...),
		QuarantinedFiles: append([]string{}, s.quarantined...),
	}
	switch {
	// STATE — Distinguish closed, failed and capacity-limited storage.
	case s.closed:
		st.State = "closed"
	case s.degraded != nil:
		st.State, st.Reason = "degraded", s.degraded.Error()
	case s.total > s.opts.CapBytes:
		st.State, st.Reason = "storage_full", ErrStorageFull.Error()
	}
	if len(s.frames) > 0 {
		oldest := s.frames[0].start
		newest := s.frames[len(s.frames)-1].end
		// RANGE — Inspect timestamps because wall-clock changes can reorder dates.
		for _, f := range s.frames { // clock changes can break time order
			if f.start.Before(oldest) {
				oldest = f.start
			}
			if f.end.After(newest) {
				newest = f.end
			}
		}
		st.OldestStartUTC, st.NewestEndUTC = &oldest, &newest
	}
	return st
}

// isNotExist reports whether err means the file is already gone.
func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
