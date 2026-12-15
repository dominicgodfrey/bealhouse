package config

import "testing"

// deploy.sh stamps the commit at link time, and that stamp is the answer.
func TestTheDeployedRevisionWins(t *testing.T) {
	old := revision
	t.Cleanup(func() { revision = old })

	revision = "1535146abcde"
	if got := Revision(); got != "1535146abcde" {
		t.Errorf("Revision() = %q, want the stamped commit", got)
	}

	// With no stamp it still says something rather than nothing: a test
	// binary records no commit, so here that is "unknown".
	revision = ""
	if got := Revision(); got == "" {
		t.Error("Revision() is empty with no stamp; want a commit or \"unknown\"")
	}
}
