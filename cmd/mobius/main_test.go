package main

import (
	"os"
	"testing"
)

// TestMain removes MOBIUS_API_KEY_FILE before any test runs. A coding agent
// that Mobius Developer starts has it set, and it outranks MOBIUS_API_KEY and
// the saved profile, so the tests that set those would otherwise use the
// agent's own token.
func TestMain(m *testing.M) {
	_ = os.Unsetenv(apiKeyFileEnv)
	os.Exit(m.Run())
}
