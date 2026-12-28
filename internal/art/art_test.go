package art

import "testing"

func TestOneAddressLeavesArtFetchesForOthers(t *testing.T) {
	var fetches Fetches
	take := func(address string, want bool) {
		t.Helper()
		if fetches.Take(address) != want {
			t.Fatalf("taking a place for %s should be %t", address, want)
		}
	}
	for range 8 {
		take("greedy", true)
	}
	take("greedy", false)
	for _, address := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		take(address, true)
	}
	take("late", false)
	fetches.Give("greedy")
	take("greedy", true)
}
