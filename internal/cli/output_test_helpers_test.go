package cli

import "testing"

// enableVerbose turns on --verbose for one test, for checks of housekeeping
// messages that are silent by default.
func enableVerbose(t *testing.T) {
	t.Helper()
	verbose = true
	t.Cleanup(func() { verbose = false })
}
