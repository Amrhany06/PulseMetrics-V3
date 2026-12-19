// Reads: fetch one window by ID, or scan a filtered range with a cursor.
//
// Ordering (review decision 3): results come in APPEND order, which a single
// writer makes strictly monotonic even if the wall clock jumps. UTC times are
// used only to filter. The cursor is "<segment>:<offset>" of the next frame
// to consider, which stays meaningful across restarts.
package store

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"pulsemetrics/internal/model"
)

// Filter selects frames for Scan.
type Filter struct {
	Name       string    // only frames containing this metric ("" = all)
	AlertsOnly bool      // only frames with alert transitions
	From, To   time.Time // overlap filter; zero values mean unbounded
	Limit      int       // 1..MaxQueryRecords (0 means MaxQueryRecords)
	Cursor     string    // from a previous Result.Next, or ""
}

// Record is one returned frame.
type Record struct {
	Cursor string // position of this frame (Next points to the first unread frame)
	Batch  model.WindowBatch
}

// Result of a Scan.
type Result struct {
	Records []Record
	// Next is the cursor for the following page, or "" when there are no
	// more candidate frames.
	Next string
}

// Get returns the batch with the given window ID.
func (s *Store) Get(id string) (model.WindowBatch, error) {
	// LOCK — Keep retention from deleting the file while Get reads it.
	s.mu.RLock()
	defer s.mu.RUnlock()
	num, ok := s.byID[id]
	if !ok {
		return model.WindowBatch{}, ErrNotFound
	}
	// OFFSET — Convert a stable frame number to a current slice index.
	return s.readFrame(s.frames[num-s.base])
}

// Scan returns matching frames in append order, at most Limit per call.
func (s *Store) Scan(f Filter) (Result, error) {
	// PAGE — Bound each response even if the caller omits a limit.
	if f.Limit <= 0 || f.Limit > MaxQueryRecords {
		f.Limit = MaxQueryRecords
	}
	// READ — Hold shared access until all selected records are loaded.
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Candidate frame numbers, ascending.
	var candidates []uint64
	switch {
	// FILTER — Use the smaller transition or name index when possible.
	case f.AlertsOnly:
		candidates = s.alerts
	case f.Name != "":
		candidates = s.byName[f.Name]
	default:
		// ALL — Without a filter, consider every retained frame in append order.
		candidates = make([]uint64, len(s.frames))
		for i := range candidates {
			candidates[i] = s.base + uint64(i)
		}
	}

	// Resume at the cursor: the first candidate at or after that position.
	startNum := s.base
	if f.Cursor != "" {
		// RESUME — Decode the first unread segment and byte offset.
		n, err := s.cursorToNumber(f.Cursor)
		if err != nil {
			return Result{}, err
		}
		startNum = n
	}
	// SEARCH — Jump to the first eligible candidate with binary search.
	i := sort.Search(len(candidates), func(k int) bool { return candidates[k] >= startNum })

	var res Result
	for ; i < len(candidates); i++ {
		ref := s.frames[candidates[i]-s.base]
		// Overlap test: keep frames that end after From and start before To.
		if !f.From.IsZero() && ref.end.Before(f.From) {
			continue
		}
		if !f.To.IsZero() && ref.start.After(f.To) {
			continue
		}
		// LIMIT — Return the position of the next unread record as the cursor.
		if len(res.Records) == f.Limit {
			res.Next = cursorOf(ref)
			break
		}
		// LOAD — Read payload bytes only after matching the time filters.
		b, err := s.readFrame(ref)
		if err != nil {
			return Result{}, err
		}
		res.Records = append(res.Records, Record{Cursor: cursorOf(ref), Batch: b})
	}
	return res, nil
}

// cursorOf encodes a frame position.
func cursorOf(r frameRef) string { return fmt.Sprintf("%d:%d", r.seg, r.off) }

// cursorToNumber finds the first frame at or after the cursor position.
// A cursor pointing into deleted history resumes at the oldest frame.
func (s *Store) cursorToNumber(c string) (uint64, error) {
	segStr, offStr, ok := strings.Cut(c, ":")
	seg, err1 := strconv.ParseUint(segStr, 10, 64)
	off, err2 := strconv.ParseInt(offStr, 10, 64)
	if !ok || err1 != nil || err2 != nil || off < 0 {
		return 0, fmt.Errorf("store: invalid cursor %q", c)
	}
	// SEARCH — Translate a disk location back into a frame number.
	i := sort.Search(len(s.frames), func(k int) bool {
		r := s.frames[k]
		return r.seg > seg || (r.seg == seg && r.off >= off)
	})
	return s.base + uint64(i), nil
}

// readFrame reads one frame with ReadAt and verifies length and checksum
// before decoding. Caller holds at least the read lock.
func (s *Store) readFrame(ref frameRef) (model.WindowBatch, error) {
	path := s.segmentPath(ref.seg)
	// READ — Open the referenced segment without changing its write position.
	f, err := os.Open(path)
	if err != nil {
		return model.WindowBatch{}, fmt.Errorf("store: open %s: %w", path, err)
	}
	// CLEANUP — Close f even when a later operation returns an error.
	defer f.Close()

	// BUFFER — Allocate enough room for the expected frame and both boundaries.
	buf := make([]byte, lenSize+int(ref.payloadLen)+crcSize)
	// SEEK — ReadAt fetches the exact indexed range in one positional read.
	if _, err := f.ReadAt(buf, ref.off); err != nil {
		return model.WindowBatch{}, fmt.Errorf("store: read %s@%d: %w", path, ref.off, err)
	}
	// VERIFY — Reject changed length or CRC before decoding the batch.
	if binary.LittleEndian.Uint32(buf) != ref.payloadLen || !frameCRCValid(buf) {
		return model.WindowBatch{}, fmt.Errorf("store: %s@%d: frame changed on disk (length or checksum mismatch)", path, ref.off)
	}
	var b model.WindowBatch
	// DECODE — Reject a payload that cannot be read into the expected Go type.
	if err := json.Unmarshal(buf[lenSize:lenSize+int(ref.payloadLen)], &b); err != nil {
		return model.WindowBatch{}, fmt.Errorf("store: decode %s@%d: %w", path, ref.off, err)
	}
	return b, nil
}

// Describe returns where a window lives on disk, for the defense demo
// ("show an actual segment and its index lookup").
func (s *Store) Describe(id string) (segmentPath string, offset int64, payloadBytes uint32, err error) {
	// LOCATION — Resolve the segment and offset shown in Metric History.
	s.mu.RLock()
	defer s.mu.RUnlock()
	num, ok := s.byID[id]
	if !ok {
		return "", 0, 0, ErrNotFound
	}
	r := s.frames[num-s.base]
	return s.segmentPath(r.seg), r.off, r.payloadLen, nil
}
