package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func powerIntent() InstancePowerIntent {
	return InstancePowerIntent{
		InstancePowerBinding: InstancePowerBinding{Provider: "proxmox-ve", InstanceID: "pve01/101", Endpoint: "pve.example.test:8006",
			InstanceName: "paper-staging", AdapterID: "hosting.proxmox", EnvironmentID: "staging"},
		Action: "start", OperationID: "operation-1", StepID: "step-1", Requester: "gsc@pve!controller", KnownTasks: []string{"task-0"},
	}
}

func openPowerStore(t *testing.T, path string) *BoltStore {
	t.Helper()
	opened, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() }) // Closing twice is harmless; the test reopens the file.
	return opened
}

func beginPower(t *testing.T, s *BoltStore, after uint64) InstancePowerRecord {
	t.Helper()
	record, err := s.BeginInstancePower(powerIntent(), after)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestInstancePowerSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := openPowerStore(t, path)
	if _, err := s.GetInstancePower("proxmox-ve", "pve01/101"); !errors.Is(err, ErrInstancePowerNotFound) {
		t.Fatalf("before any request: %v", err)
	}
	began := beginPower(t, s, 0)
	want, err := s.RecordInstancePowerTask(began, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if want.State != InstancePowerPending || want.TaskID != "task-1" || want.Generation != 1 {
		t.Fatalf("recorded = %+v, want pending task-1 of generation 1", want)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPowerStore(t, path)
	got, err := s.GetInstancePower("proxmox-ve", "pve01/101")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened = %+v, %v, want %+v", got, err, want)
	}
	if _, err := s.GetInstancePower("proxmox-ve", "pve01/102"); !errors.Is(err, ErrInstancePowerNotFound) {
		t.Fatalf("another instance: %v", err)
	}
}

func TestInstancePowerAllowsOnePendingRequest(t *testing.T) {
	s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
	first := beginPower(t, s, 0)
	other := powerIntent()
	other.AdapterID, other.EnvironmentID, other.Endpoint = "hosting.other", "production", "other:8006"
	if _, err := s.BeginInstancePower(other, 0); !errors.Is(err, ErrInstancePowerPending) {
		t.Fatalf("second request = %v, want ErrInstancePowerPending", err)
	}
	settled, err := s.SettleInstancePower(first, "reached")
	if err != nil || settled.State != InstancePowerSettled || settled.SettledReason != "reached" {
		t.Fatalf("settled = %+v, %v", settled, err)
	}
	for _, after := range []uint64{0, 2} {
		if _, err := s.BeginInstancePower(powerIntent(), after); !errors.Is(err, ErrInstancePowerStale) {
			t.Fatalf("request prepared after generation %d = %v, want ErrInstancePowerStale", after, err)
		}
	}
	if second := beginPower(t, s, 1); second.Generation != 2 || second.TaskID != "" {
		t.Fatalf("next request = %+v, want generation 2 without a task", second)
	}
}

func refuseStalePower(t *testing.T, s *BoltStore, name string, seen InstancePowerRecord, want error) {
	t.Helper()
	if _, err := s.SettleInstancePower(seen, "reached"); !errors.Is(err, want) {
		t.Fatalf("%s: settle = %v, want %v", name, err, want)
	}
	if _, err := s.RecordInstancePowerTask(seen, "task-1"); !errors.Is(err, want) {
		t.Fatalf("%s: record task = %v, want %v", name, err, want)
	}
}

func TestInstancePowerRefusesStaleChanges(t *testing.T) {
	s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
	refuseStalePower(t, s, "no request", InstancePowerRecord{InstancePowerIntent: powerIntent()}, ErrInstancePowerNotFound)
	first := beginPower(t, s, 0)
	if _, err := s.SettleInstancePower(first, "reached"); err != nil {
		t.Fatal(err)
	}
	refuseStalePower(t, s, "already settled", first, ErrInstancePowerStale)
	second := beginPower(t, s, 1)
	refuseStalePower(t, s, "older generation", first, ErrInstancePowerStale)
	renamed := second
	renamed.InstanceName = "paper-new"
	refuseStalePower(t, s, "another binding", renamed, ErrInstancePowerStale)
	if got, err := s.GetInstancePower("proxmox-ve", "pve01/101"); err != nil || !reflect.DeepEqual(got, second) {
		t.Fatalf("after the refusals = %+v, %v, want %+v", got, err, second)
	}
}

func TestInstancePowerTaskNeverChanges(t *testing.T) {
	s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
	record := beginPower(t, s, 0)
	for _, step := range []struct {
		task string
		want error
	}{{"task-1", nil}, {"task-1", nil}, {"task-2", ErrInstancePowerStale}} {
		if _, err := s.RecordInstancePowerTask(record, step.task); !errors.Is(err, step.want) {
			t.Fatalf("record %s = %v, want %v", step.task, err, step.want)
		}
	}
	if _, err := s.SettleInstancePower(record, ""); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("settle without a reason = %v, want ErrInvalidRecord", err)
	}
	if got, err := s.GetInstancePower("proxmox-ve", "pve01/101"); err != nil || got.TaskID != "task-1" || got.State != InstancePowerPending {
		t.Fatalf("after the refusals = %+v, %v", got, err)
	}
}

func TestInstancePowerRejectsIncompleteRequests(t *testing.T) {
	s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
	for name, change := range map[string]func(*InstancePowerIntent){
		"provider":       func(i *InstancePowerIntent) { i.Provider = "" },
		"instance":       func(i *InstancePowerIntent) { i.InstanceID = "" },
		"endpoint":       func(i *InstancePowerIntent) { i.Endpoint = "" },
		"name":           func(i *InstancePowerIntent) { i.InstanceName = "" },
		"adapter":        func(i *InstancePowerIntent) { i.AdapterID = "" },
		"environment":    func(i *InstancePowerIntent) { i.EnvironmentID = "" },
		"action":         func(i *InstancePowerIntent) { i.Action = "" },
		"operation":      func(i *InstancePowerIntent) { i.OperationID = "" },
		"step":           func(i *InstancePowerIntent) { i.StepID = "" },
		"requester":      func(i *InstancePowerIntent) { i.Requester = strings.Repeat("x", 1025) },
		"known task":     func(i *InstancePowerIntent) { i.KnownTasks = []string{""} },
		"too many tasks": func(i *InstancePowerIntent) { i.KnownTasks = strings.Split(strings.Repeat("x,", 64)+"x", ",") },
	} {
		intent := powerIntent()
		change(&intent)
		if _, err := s.BeginInstancePower(intent, 0); !errors.Is(err, ErrInvalidRecord) || err.Error() != ErrInvalidRecord.Error()+": invalid instance power request" {
			t.Fatalf("%s: error = %v", name, err)
		}
	}
	if _, err := s.GetInstancePower("proxmox-ve", "pve01/101"); !errors.Is(err, ErrInstancePowerNotFound) {
		t.Fatalf("after the refusals: %v", err)
	}
}

func TestInstancePowerRefusesCorruptRecords(t *testing.T) {
	s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
	record := beginPower(t, s, 0)
	put := func(instance string, value func([]byte) []byte) {
		t.Helper()
		err := s.db.Update(func(tx *bolt.Tx) error {
			bucket := tx.Bucket(instancePowerBucket)
			return bucket.Put(instancePowerKey("proxmox-ve", instance), value(bucket.Get(instancePowerKey("proxmox-ve", "pve01/101"))))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	put("pve01/102", func(value []byte) []byte { return append([]byte(nil), value...) })
	if _, err := s.GetInstancePower("proxmox-ve", "pve01/102"); !errors.Is(err, ErrCorruptStore) {
		t.Fatalf("record under another instance = %v, want ErrCorruptStore", err)
	}
	for _, value := range []string{"{", `{}`, `{"state":"settled"}`} {
		put("pve01/101", func([]byte) []byte { return []byte(value) })
		_, getErr := s.GetInstancePower("proxmox-ve", "pve01/101")
		_, beginErr := s.BeginInstancePower(powerIntent(), 0)
		_, settleErr := s.SettleInstancePower(record, "reached")
		for _, err := range []error{getErr, beginErr, settleErr} {
			if !errors.Is(err, ErrCorruptStore) {
				t.Fatalf("%q: error = %v, want ErrCorruptStore", value, err)
			}
		}
	}
}

// TestInstancePowerRefusesImpossibleRecords: each record is complete except
// for one value that this store never writes.
func TestInstancePowerRefusesImpossibleRecords(t *testing.T) {
	for name, change := range map[string]func(*InstancePowerRecord){
		"no generation":          func(r *InstancePowerRecord) { r.Generation = 0 },
		"no request time":        func(r *InstancePowerRecord) { r.RequestedAt = time.Time{} },
		"oversized task ID":      func(r *InstancePowerRecord) { r.TaskID = strings.Repeat("x", 1025) },
		"pending with a reason":  func(r *InstancePowerRecord) { r.SettledReason = "reached" },
		"settled without reason": func(r *InstancePowerRecord) { r.State = InstancePowerSettled },
	} {
		s := openPowerStore(t, filepath.Join(t.TempDir(), "state.db"))
		record := beginPower(t, s, 0)
		change(&record)
		if err := s.db.Update(func(tx *bolt.Tx) error { return putInstancePower(tx.Bucket(instancePowerBucket), record) }); err != nil {
			t.Fatal(err)
		}
		_, err := s.GetInstancePower("proxmox-ve", "pve01/101")
		if !errors.Is(err, ErrCorruptStore) || err.Error() != ErrCorruptStore.Error()+": invalid instance power request" {
			t.Fatalf("%s: error = %v, want an invalid record", name, err)
		}
	}
}
