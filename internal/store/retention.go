// Retention: delete whole sealed segments that are older than the retention
// period, then enforce the disk cap and the index bound by deleting the
// oldest sealed segments. The active segment is never deleted, and index
// entries are removed only after the file deletion succeeded.
package store

import (
	"fmt"
	"os"
	"time"
)

// EnforceRetention applies the age rule and the cap. The daemon calls it
// once a minute; Append also calls makeRoom before each write.
func (s *Store) EnforceRetention(now time.Time) error {
	// LOCK — Retention changes both files and indexes, requiring exclusive access.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}

	// CUTOFF — Subtract the retention duration from the supplied time.
	cutoff := now.Add(-s.opts.Retention)
	// Age rule: a sealed segment whose newest frame ended before the cutoff
	// is wholly older than the retention period. Segments are in creation
	// order, so stop at the first one that is still needed.
	// AGE — Keep the active segment and any segment containing recent frames.
	for len(s.segments) > 1 && s.segments[0].maxEnd.Before(cutoff) {
		if err := s.deleteOldest("older than retention period"); err != nil {
			return err
		}
	}
	return s.makeRoom(0)
}

// makeRoom deletes oldest sealed segments until extra more bytes fit under
// the cap and the frame index has room. Caller holds the write lock.
func (s *Store) makeRoom(extra int64) error {
	// CAP — Check both remaining bytes and space for another index entry.
	for s.total+extra > s.opts.CapBytes || len(s.frames)+1 > s.opts.MaxFrames {
		if len(s.segments) <= 1 {
			// Only the active segment is left: we may not delete it.
			return ErrStorageFull
		}
		reason := "disk cap reached"
		// REASON — Distinguish an index limit from the disk byte limit.
		if len(s.frames)+1 > s.opts.MaxFrames {
			reason = "index frame limit reached"
		}
		if err := s.deleteOldest(reason); err != nil {
			return err
		}
	}
	return nil
}

// deleteOldest removes segments[0] (never the active one) and its index
// entries. Caller holds the write lock.
func (s *Store) deleteOldest(reason string) error {
	seg := s.segments[0]
	// DELETE — Remove the sealed file before forgetting its frame references.
	if err := os.Remove(seg.path); err != nil && !isNotExist(err) {
		// Leave the index untouched: the data is still on disk and readable.
		return fmt.Errorf("store: delete segment %d: %w", seg.id, err)
	}
	// SYNC — Request persistence of the directory change where supported.
	if err := syncDir(s.opts.Dir); err != nil {
		s.opts.Logf("pulsestore: directory sync failed (continuing): %v", err)
	}

	// The segment's frames are a prefix of s.frames, because frames are
	// indexed in segment order.
	n := 0
	for n < len(s.frames) && s.frames[n].seg == seg.id {
		// FORGET — Remove stale window IDs as the retained slice advances.
		delete(s.byID, s.frames[n].id)
		n++
	}
	// TRIM — Discard references for the deleted segment as a group.
	s.frames = s.frames[n:]
	s.base += uint64(n)

	// Drop references below the new base from the secondary indexes.
	for name, nums := range s.byName {
		nums = trimBelow(nums, s.base)
		if len(nums) == 0 {
			delete(s.byName, name)
		} else {
			s.byName[name] = nums
		}
	}
	s.alerts = trimBelow(s.alerts, s.base)

	s.segments = s.segments[1:]
	s.total -= seg.size
	s.deleted++
	s.logEvent("retention: deleted segment %d (%d bytes, %d frames): %s", seg.id, seg.size, n, reason)
	return nil
}

// trimBelow removes the leading numbers smaller than base from an ascending
// slice. It copies the remainder so the old backing array can be freed.
// INDEX — Keep only frame numbers still at or above the retained base.
func trimBelow(nums []uint64, base uint64) []uint64 {
	i := 0
	for i < len(nums) && nums[i] < base {
		i++
	}
	if i == 0 {
		return nums
	}
	return append([]uint64(nil), nums[i:]...)
}
