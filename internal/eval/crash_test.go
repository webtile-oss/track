package eval

import (
	"testing"
)

// TestRunCrashRoundTrip commits cards, checks them, rebuilds the derived indexes, reopens the store, and checks the
// results. A clean store must pass every check, must not need a rebuild on reopen, and must keep every card.
func TestRunCrashRoundTrip(t *testing.T) {
	const cards = 50
	c, err := runCrash(t.Context(), t.TempDir(), cards)
	if err != nil {
		t.Fatalf("runCrash: %v", err)
	}
	if c.CheckBeforeRebuild != "ok" || c.Rebuild != "ok" || c.CheckAfterRebuild != "ok" {
		t.Fatalf("integrity checks = %q, %q, %q, want ok", c.CheckBeforeRebuild, c.Rebuild, c.CheckAfterRebuild)
	}
	if c.CardsAfterRebuild != cards || c.CardsAfterReopen != cards {
		t.Fatalf("cards after rebuild %d and reopen %d, want %d", c.CardsAfterRebuild, c.CardsAfterReopen, cards)
	}
	if c.LookupsReturningCard.Hits != cards || c.LookupsReturningCard.Total != cards {
		t.Fatalf("exact lookups = %+v, want every card back", c.LookupsReturningCard)
	}
	if c.CheckAfterReopen != "ok" {
		t.Fatalf("integrity after reopen = %q", c.CheckAfterReopen)
	}
	if c.RebuiltOnReopen {
		t.Fatal("a clean store reported a rebuild on reopen")
	}
	if c.SIGKILLLoop != killLoopNote {
		t.Fatalf("SIGKILL loop note = %q, want the go test pointer", c.SIGKILLLoop)
	}
}
