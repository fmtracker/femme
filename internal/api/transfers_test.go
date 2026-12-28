package api

import "testing"

func TestOneAddressLeavesTransferSlotsForOthers(t *testing.T) {
	var slots transfers
	for i, tt := range []struct {
		user    int64
		address string
		want    bool
	}{{1, "a", true}, {1, "b", false}, {2, "a", true}, {3, "a", false}, {4, "b", true}, {5, "c", true}, {6, "d", false}} {
		if got := slots.take(tt.user, tt.address); got != tt.want {
			t.Errorf("take %d: user %d at %s = %t", i, tt.user, tt.address, got)
		}
	}
	slots.give(1)
	if !slots.take(3, "a") {
		t.Error("a slot given back is not free")
	}
}
