package controllerruntime_test

import "testing"

func TestCreateReplyLostRestartsEverySecondRound(t *testing.T) {
	for round, want := range []bool{false, true, false, true} {
		if got := createReplyLostRestarts(round); got != want {
			t.Errorf("createReplyLostRestarts(%d) = %t, want %t", round, got, want)
		}
	}
}

func TestLostCreateLookedUpOnce(t *testing.T) {
	if err := lostCreateLookedUpOnce(1); err != nil {
		t.Fatalf("one lookup: %v", err)
	}
	for lookups, want := range map[int]string{
		0: "the lost create was looked up 0 times, want once",
		2: "the lost create was looked up 2 times, want once",
	} {
		err := lostCreateLookedUpOnce(lookups)
		if err == nil || err.Error() != want {
			t.Errorf("lostCreateLookedUpOnce(%d) = %v, want %q", lookups, err, want)
		}
	}
}
