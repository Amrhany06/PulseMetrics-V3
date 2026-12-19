// Physical file format of PulseStore segments (see docs/storage-format.md).
//
//	Segment = Header Frame*
//	Header  = "PMX1" (4 bytes) | format version uint32 LE (4 bytes)
//	Frame   = length uint32 LE | payload (UTF-8 JSON WindowBatch) | crc uint32 LE
//
// The CRC is CRC-32 IEEE over the length field AND the payload. Covering the
// length (a change from plan Rev 2, agreed in the review) means a corrupted
// length field is detected as a checksum failure instead of sending the
// reader to a random offset.
package store

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

const (
	magic         = "PMX1"
	formatVersion = 1
	headerSize    = 8 // magic + version
	lenSize       = 4 // frame length prefix
	crcSize       = 4 // frame checksum suffix
	frameOverhead = lenSize + crcSize
)

// errBadHeader is returned for a segment whose first 8 bytes are wrong.
var errBadHeader = errors.New("bad segment header")

// encodeHeader returns the 8 header bytes.
// HEADER — Segment metadata identifies the expected file format.
func encodeHeader() []byte {
	h := make([]byte, headerSize)
	copy(h, magic)
	binary.LittleEndian.PutUint32(h[4:], formatVersion)
	return h
}

// checkHeader validates the first 8 bytes of a segment.
// CHECK — Validate file metadata before walking frame offsets.
func checkHeader(h []byte) error {
	if len(h) < headerSize || string(h[:4]) != magic {
		return errBadHeader
	}
	if v := binary.LittleEndian.Uint32(h[4:]); v != formatVersion {
		return errBadHeader
	}
	return nil
}

// encodeFrame wraps payload as length | payload | crc in one buffer, so it
// can be written with a single Write call.
func encodeFrame(payload []byte) []byte {
	// LAYOUT — Allocate four length bytes, the JSON payload and four CRC bytes.
	frame := make([]byte, lenSize+len(payload)+crcSize)
	// LENGTH — Store the payload byte count in little-endian order.
	binary.LittleEndian.PutUint32(frame, uint32(len(payload)))
	// PAYLOAD — Leave the prefix intact and copy JSON directly after it.
	copy(frame[lenSize:], payload)
	// Checksum covers everything before the checksum itself.
	// CRC — Protect both the encoded length and the payload against corruption.
	sum := crc32.ChecksumIEEE(frame[:lenSize+len(payload)])
	// TRAILER — Save the checksum after the bytes it covers.
	binary.LittleEndian.PutUint32(frame[lenSize+len(payload):], sum)
	return frame
}

// frameCRCValid checks a complete frame buffer (length | payload | crc).
func frameCRCValid(frame []byte) bool {
	// BOUNDARY — Exclude the checksum field from its own calculation.
	n := len(frame) - crcSize
	// EXPECTED — Read the stored checksum from the final four bytes.
	want := binary.LittleEndian.Uint32(frame[n:])
	// COMPARE — A mismatch signals damaged or altered frame contents.
	return crc32.ChecksumIEEE(frame[:n]) == want
}
