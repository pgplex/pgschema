package testutil

import (
	"testing"

	"github.com/spf13/pflag"
)

// ResetFlags gives flags their defaults back, now and when the test ends.
// Commands and the variables behind their flags are package globals, so a value
// set by one run, or by a test directly, would otherwise still be there in the
// next.
func ResetFlags(t testing.TB, flags *pflag.FlagSet) {
	t.Helper()
	reset := func() {
		flags.VisitAll(func(f *pflag.Flag) {
			if f.Value.String() != f.DefValue {
				if err := f.Value.Set(f.DefValue); err != nil {
					t.Errorf("Failed to reset --%s: %v", f.Name, err)
				}
			}
			f.Changed = false
		})
	}
	reset()
	t.Cleanup(reset)
}
