package connect

import (
	"slices"
	"testing"
)

// The lab's panel, quiet and unset (2026-12-05).
func TestSystemFlagsSet(t *testing.T) {
	got := SystemFlagsSet([]byte{0x00, 0x20, 0x08, 0x00, 0x00, 0x00, 0x80, 0x00})
	if !slices.Equal(got, []int{13, 19, 55}) {
		t.Fatalf("flags %v", got)
	}
	if SystemFlags[13] != "System Open" || SystemFlags[19] != "UDL Call Active" || SystemFlags[55] != "Com 1 Power On" {
		t.Errorf("names %q %q %q", SystemFlags[13], SystemFlags[19], SystemFlags[55])
	}
	if got := SystemFlagsSet(SystemFlagsBody(0, 1, 63)); !slices.Equal(got, []int{0, 1, 63}) {
		t.Errorf("round trip %v", got)
	}
	if SystemFlagKind(SysMainsOff) != SystemFault || SystemFlagKind(SysServiceRequired) != SystemAttention ||
		SystemFlagKind(SysSystemOpen) != SystemStatus || SystemFlagKind(99) != SystemStatus {
		t.Error("kinds")
	}
}
