// Tests for configuration defaults, loading and validation.
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDefaultIsValid: the shipped defaults must always pass validation,
// otherwise the daemon could not start without a config file.
func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatalf("defaults should be valid, got: %v", err)
	}
}

// TestValidateReportsEveryProblem: several bad fields are reported together
// so the user can fix them in one edit.
func TestValidateReportsEveryProblem(t *testing.T) {
	cfg := Default()
	// INVALID — Combine three independent configuration mistakes.
	cfg.UDPAddr = "no-port"
	cfg.WindowSeconds = 0
	cfg.CardinalityRegisters = 1000 // not a power of two

	err := cfg.Validate()
	// NEGATIVE — This case expects the operation to fail.
	if err == nil {
		t.Fatal("expected validation errors")
	}
	// REPORT — Every bad setting must appear in the combined error.
	for _, want := range []string{"udp_addr", "window_seconds", "power of two"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %q", err, want)
		}
	}
}

// TestLoadKeepsDefaultsAndRejectsTypos: a partial file overrides only what
// it names, and a misspelled key is an error rather than silently ignored.
func TestLoadKeepsDefaultsAndRejectsTypos(t *testing.T) {
	// ISOLATION — Go removes this temporary test directory after the test.
	dir := t.TempDir()

	// OVERLAY — Change one setting while leaving the queue at its default.
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte(`{"window_seconds": 5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(good)
	// FAIL — Stop this test before using a failed setup result.
	if err != nil {
		t.Fatalf("load good config: %v", err)
	}
	if cfg.WindowSeconds != 5 || cfg.QueueCapacity != Default().QueueCapacity {
		t.Errorf("got window=%d queue=%d, want 5 and default queue", cfg.WindowSeconds, cfg.QueueCapacity)
	}

	// STRICT — A misspelled field must fail rather than silently use a default.
	typo := filepath.Join(dir, "typo.json")
	if err := os.WriteFile(typo, []byte(`{"queue_capacty": 10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(typo); err == nil {
		t.Error("expected an error for the unknown key queue_capacty")
	}
}
