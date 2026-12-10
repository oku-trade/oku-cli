package cli

import "testing"

func TestCheckListLimit(t *testing.T) {
	for _, n := range []int{0, -3} {
		if _, err := checkListLimit(n); err == nil {
			t.Fatalf("limit %d accepted", n)
		}
	}
	if n, err := checkListLimit(1); err != nil || n != 1 {
		t.Fatalf("limit 1: %d %v", n, err)
	}
}
