//go:build windows

package install

import (
	"slices"
	"testing"
	"unsafe"
)

// TestEnvironmentLParamIsUTF16Environment checks the lParam
// sent with WM_SETTINGCHANGE is "Environment" in UTF-16
// with a NUL terminator.
func TestEnvironmentLParamIsUTF16Environment(t *testing.T) {
	p, err := environmentLParam()
	if err != nil {
		t.Fatalf("environmentLParam: %v", err)
	}
	want := []uint16{'E', 'n', 'v', 'i', 'r', 'o', 'n', 'm', 'e', 'n', 't', 0}
	got := unsafe.Slice(p, len(want))
	if !slices.Equal(got, want) {
		t.Errorf("environmentLParam = %v, want %v", got, want)
	}
}
