package terr

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorAndCodeOf(t *testing.T) {
	cause := errors.New("disk full")
	err := Wrap(CodeStoreUnavailable, "open db", cause)
	wrapped := fmt.Errorf("outer: %w", err)

	code, ok := CodeOf(wrapped)
	if !ok || code != CodeStoreUnavailable {
		t.Fatalf("CodeOf = (%q, %v), want (%q, true)", code, ok, CodeStoreUnavailable)
	}
	if !errors.Is(wrapped, cause) {
		t.Fatalf("expected wrapped error to unwrap to cause")
	}
	if _, ok := CodeOf(cause); ok {
		t.Fatalf("expected plain error to have no terr.Code")
	}
}
