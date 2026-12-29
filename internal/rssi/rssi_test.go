package rssi

import "testing"

func TestInterpolate(t *testing.T) {
	interp := DefaultMMDVMHS()
	if got := interp.Interpolate(43); got != -43 {
		t.Fatalf("expected -43, got %d", got)
	}
	if got := interp.Interpolate(96); got != -96 {
		t.Fatalf("expected -96, got %d", got)
	}
	if got := interp.Interpolate(20); got != -43 {
		t.Fatalf("expected clamp -43, got %d", got)
	}
	if got := interp.Interpolate(200); got != -141 {
		t.Fatalf("expected clamp -141, got %d", got)
	}
}
