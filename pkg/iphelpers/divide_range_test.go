package iphelpers

import "testing"

func TestDivideRangeBySizeInvalidSliceSize(t *testing.T) {
	for _, sliceSize := range []string{"abc", "33", "-1", "0"} {
		slices, err := DivideRangeBySize("192.168.1.0/24", sliceSize)
		if err == nil {
			t.Errorf("DivideRangeBySize with slice size %q: expected error, got slices %v", sliceSize, slices)
		}
		if slices != nil {
			t.Errorf("DivideRangeBySize with slice size %q: expected nil slices, got %v", sliceSize, slices)
		}
	}
}
