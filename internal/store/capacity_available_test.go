package store

import (
	"errors"
	"testing"
)

// TestCheckCapacityMatchesReserveCapacity proves the check predicts what a
// reservation would do and stores nothing itself.
func TestCheckCapacityMatchesReserveCapacity(t *testing.T) {
	store := openTestStore(t)
	held := capacityRequest("op-held", "server-held", "staging", "staging")
	reserve(t, store, held)
	conflicting := held
	conflicting.ServerID = "server-other"
	for _, tc := range []struct {
		name         string
		request      CapacityReservation
		total, group int
		want         error
	}{
		{"free", capacityRequest("op-new", "server-new", "staging", "staging"), 2, 2, nil},
		{"total limit", capacityRequest("op-new", "server-new", "staging", "other"), 1, 1, ErrCapacityReached},
		{"group limit", capacityRequest("op-new", "server-new", "staging", "staging"), 2, 1, ErrCapacityReached},
		{"server already holds a slot", capacityRequest("op-new", "server-held", "staging", "staging"), 2, 2, ErrCapacityOccupied},
		{"the same request again", held, 1, 1, nil},
		{"the same operation for another server", conflicting, 2, 2, ErrCapacityConflict},
		{"no operation", CapacityReservation{}, 2, 2, ErrInvalidRecord},
		{"no total limit", capacityRequest("op-new", "server-new", "staging", "staging"), 0, 2, ErrInvalidRecord},
		{"no group limit", capacityRequest("op-new", "server-new", "staging", "staging"), 2, 0, ErrInvalidRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.CheckCapacity(tc.request, tc.total, tc.group); !errors.Is(err, tc.want) {
				t.Fatalf("CheckCapacity = %v, want %v", err, tc.want)
			}
			stored, err := store.ListCapacityReservations()
			if err != nil || len(stored) != 1 {
				t.Fatalf("reservations after a check = %d, %v; want only the held one", len(stored), err)
			}
		})
	}
}
