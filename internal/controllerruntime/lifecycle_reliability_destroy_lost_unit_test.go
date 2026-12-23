package controllerruntime_test

import "testing"

func TestLostDestroyProved(t *testing.T) {
	held := map[string]int{destroyCall: 1, inspectInstanceCall: 3}
	for _, tc := range []struct {
		name                  string
		destroys, inspections int
		want                  string
	}{
		{"proved", 1, 5, ""},
		{"never destroyed", 0, 5, "the VM was destroyed 0 times, want once"},
		{"repeated", 2, 5, "the VM was destroyed 2 times, want once"},
		{"taken for granted", 1, 4, "the VM was inspected 1 times after the lost destroy reply, want 2"},
		{"inspected again", 1, 6, "the VM was inspected 3 times after the lost destroy reply, want 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := lostDestroyProved(held, map[string]int{destroyCall: tc.destroys, inspectInstanceCall: tc.inspections})
			if got := errorText(err); got != tc.want {
				t.Errorf("lostDestroyProved = %q, want %q", got, tc.want)
			}
		})
	}
}
