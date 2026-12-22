package backuppolicy

import (
	"reflect"
	"testing"
	"time"
)

func TestResolveDefaultsAndExplicitUnlimitedRetention(t *testing.T) {
	defaults, err := Resolve(Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Schedule != (Interval{Every: 9, Unit: Hour}) || defaults.KeepLast != 5 {
		t.Fatalf("defaults = %#v, want every 9 hours and five backups", defaults)
	}

	zero := uint64(0)
	custom, err := Resolve(Policy{Retention: &Retention{KeepLast: &zero}})
	if err != nil {
		t.Fatal(err)
	}
	if custom.KeepLast != 0 {
		t.Fatalf("explicit zero retention = %d, want unlimited", custom.KeepLast)
	}
}

func TestResolveSupportsMinuteThroughYearSchedules(t *testing.T) {
	for _, interval := range []Interval{
		{Every: 5, Unit: Minute}, {Every: 9, Unit: Hour}, {Every: 2, Unit: Day},
		{Every: 2, Unit: Week}, {Every: 1, Unit: Month}, {Every: 1, Unit: Year},
	} {
		if _, err := Resolve(Policy{Schedule: &interval}); err != nil {
			t.Errorf("Resolve(%#v): %v", interval, err)
		}
	}
	for _, interval := range []Interval{{Unit: Hour}, {Every: 1, Unit: "fortnights"}, {Every: 1_201, Unit: Month}} {
		if err := ValidateInterval(interval); err == nil {
			t.Errorf("ValidateInterval(%#v) succeeded", interval)
		}
	}
}

func TestNextOccurrenceUsesElapsedMinutesAndHours(t *testing.T) {
	anchor := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := NextOccurrence(anchor, anchor.Add(6*time.Minute), Interval{Every: 5, Unit: Minute})
	if err != nil || !got.Equal(anchor.Add(10*time.Minute)) {
		t.Fatalf("next 5-minute occurrence = %s, err=%v", got, err)
	}
	got, err = NextOccurrence(anchor, anchor.Add(9*time.Hour), Interval{Every: 9, Unit: Hour})
	if err != nil || !got.Equal(anchor.Add(18*time.Hour)) {
		t.Fatalf("next 9-hour occurrence = %s, err=%v", got, err)
	}
}

func TestNextOccurrenceUsesCalendarMonthsAndRetainsAnchorDay(t *testing.T) {
	location := time.FixedZone("test", -8*60*60)
	anchor := time.Date(2026, time.January, 31, 9, 30, 0, 0, location)
	got, err := NextOccurrence(anchor, time.Date(2026, time.February, 1, 0, 0, 0, 0, location), Interval{Every: 1, Unit: Month})
	if err != nil || !got.Equal(time.Date(2026, time.February, 28, 9, 30, 0, 0, location)) {
		t.Fatalf("next monthly occurrence = %s, err=%v", got, err)
	}
	got, err = NextOccurrence(anchor, time.Date(2026, time.February, 28, 9, 30, 0, 0, location), Interval{Every: 1, Unit: Month})
	if err != nil || !got.Equal(time.Date(2026, time.March, 31, 9, 30, 0, 0, location)) {
		t.Fatalf("monthly occurrence drifted from anchor day: %s, err=%v", got, err)
	}
}

func TestNextOccurrenceHandlesLeapDayAndLocalCalendarDays(t *testing.T) {
	anchor := time.Date(2024, time.February, 29, 9, 0, 0, 0, time.UTC)
	got, err := NextOccurrence(anchor, anchor, Interval{Every: 1, Unit: Year})
	if err != nil || !got.Equal(time.Date(2025, time.February, 28, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("next annual occurrence = %s, err=%v", got, err)
	}

	location, err := time.LoadLocation("America/Vancouver")
	if err != nil {
		t.Skipf("local time zone database unavailable: %v", err)
	}
	dayAnchor := time.Date(2026, time.March, 7, 9, 0, 0, 0, location)
	got, err = NextOccurrence(dayAnchor, dayAnchor, Interval{Every: 1, Unit: Day})
	want := time.Date(2026, time.March, 8, 9, 0, 0, 0, location)
	if err != nil || !got.Equal(want) {
		t.Fatalf("next local calendar day = %s, want %s, err=%v", got, want, err)
	}
}

func TestNextOccurrenceRequiresAnchoredValidTimes(t *testing.T) {
	if _, err := NextOccurrence(time.Time{}, time.Now(), Interval{Every: 1, Unit: Day}); err == nil {
		t.Fatal("NextOccurrence accepted a missing anchor")
	}
}

func TestPruneCandidatesKeepsNewestVerifiedBackupsAndProtectedHistory(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	backups := []Backup{
		{ID: "b1", CreatedAt: base, Verified: true},
		{ID: "b2", CreatedAt: base.Add(time.Hour), Verified: true, Protected: true},
		{ID: "b3", CreatedAt: base.Add(2 * time.Hour), Verified: true},
		{ID: "b4", CreatedAt: base.Add(3 * time.Hour), Verified: true},
		{ID: "b5", CreatedAt: base.Add(4 * time.Hour), Verified: true},
		{ID: "b6", CreatedAt: base.Add(5 * time.Hour), Verified: true},
		{ID: "uploading", CreatedAt: base.Add(6 * time.Hour), Verified: false},
	}
	candidates, err := PruneCandidates(backups, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(candidates), []string{"b1"}) {
		t.Fatalf("prune candidates = %v, want oldest verified unprotected backup b1", ids(candidates))
	}
	if all, err := PruneCandidates(backups, 0); err != nil || len(all) != 0 {
		t.Fatalf("unlimited retention candidates = %v, err=%v", ids(all), err)
	}
}

func TestPruneCandidatesPreservesRetentionWindow(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	pinned := Backup{ID: "pinned", CreatedAt: base, Verified: true, Protected: true}
	old := Backup{ID: "old", CreatedAt: base.Add(time.Hour), Verified: true}
	recent := Backup{ID: "recent", CreatedAt: base.Add(2 * time.Hour), Verified: true}
	latest := Backup{ID: "latest", CreatedAt: base.Add(3 * time.Hour), Verified: true}
	uploading := Backup{ID: "uploading", CreatedAt: base.Add(4 * time.Hour)}
	tied := Backup{ID: "also-recent", CreatedAt: recent.CreatedAt, Verified: true}

	for _, tc := range []struct {
		name      string
		inventory []Backup
		keep      uint64
		want      []string
	}{
		{"pinned oldest cannot displace latest", []Backup{latest, pinned}, 1, []string{}},
		{"only surplus unprotected history", []Backup{latest, old, uploading, pinned, recent}, 2, []string{"old"}},
		{"retain all ties at cutoff", []Backup{latest, recent, old, tied}, 2, []string{"old"}},
		{"order older ties by ID", []Backup{latest, recent, old, tied}, 1, []string{"old", "also-recent", "recent"}},
		{"oversized limit", []Backup{old, latest}, ^uint64(0), []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]Backup(nil), tc.inventory...)
			got, err := PruneCandidates(tc.inventory, tc.keep)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids(got), tc.want) {
				t.Errorf("prune candidates = %v, want %v", ids(got), tc.want)
			}
			if !reflect.DeepEqual(tc.inventory, before) {
				t.Fatal("prune selection changed the caller's inventory")
			}
		})
	}
}

func TestPruneCandidatesRejectsAmbiguousInventory(t *testing.T) {
	created := time.Now().UTC()
	for name, inventory := range map[string][]Backup{
		"missing ID":   {{CreatedAt: created, Verified: true}},
		"missing time": {{ID: "backup", Verified: true}},
		"duplicate ID": {{ID: "same", CreatedAt: created}, {ID: "same", CreatedAt: created.Add(time.Minute)}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := PruneCandidates(inventory, 1); err == nil {
				t.Fatal("ambiguous inventory was accepted")
			}
		})
	}
}

func ids(backups []Backup) []string {
	result := make([]string, len(backups))
	for i, backup := range backups {
		result[i] = backup.ID
	}
	return result
}
