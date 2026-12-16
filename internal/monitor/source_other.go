//go:build !windows && !linux

// Other platforms (for example macOS): monitoring is not implemented, and
// the daemon reports it as unavailable rather than inventing values.
package monitor

import "errors"

// newSource reports that this platform has no adapter.
func newSource() (source, error) {
	// FALLBACK — Report a missing platform adapter without inventing host data.
	return nil, errors.New("system monitoring is not implemented on this platform")
}
