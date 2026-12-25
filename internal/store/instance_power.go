package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	instancePowerBucketName = "instance_power_requests"
	maxInstancePowerText    = 1024
	maxInstancePowerTasks   = 64
)

var instancePowerBucket = []byte(instancePowerBucketName)

var (
	ErrInstancePowerNotFound = errors.New("no power request is recorded for this instance")
	ErrInstancePowerPending  = errors.New("an earlier power request for this instance is not settled")
	ErrInstancePowerStale    = errors.New("the recorded power request for this instance has changed")
)

// InstancePowerBinding names exactly what a power request may act on. The
// record is keyed by provider and instance alone, so renaming the adapter,
// environment or endpoint cannot hide an unsettled request.
type InstancePowerBinding struct {
	Provider      string `json:"provider"`
	InstanceID    string `json:"instance_id"`
	Endpoint      string `json:"endpoint"`
	InstanceName  string `json:"instance_name"`
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
}

// InstancePowerState says whether a power request may still take effect.
type InstancePowerState string

const (
	InstancePowerPending InstancePowerState = "pending"
	InstancePowerSettled InstancePowerState = "settled"
)

// InstancePowerIntent is a power request about to be sent. It holds no secret.
type InstancePowerIntent struct {
	InstancePowerBinding
	Action      string `json:"action"`
	OperationID string `json:"operation_id"`
	StepID      string `json:"step_id"`
	// Requester is the provider identity that sends the request.
	Requester string `json:"requester"`
	// KnownTasks are the matching provider tasks that existed beforehand, so
	// a task that appears later can be told apart from them.
	KnownTasks []string `json:"known_tasks,omitempty"`
}

// InstancePowerRecord is the durable state of an instance's latest power
// request. Generation grows by one with each request and fences every change.
type InstancePowerRecord struct {
	InstancePowerIntent
	Generation    uint64             `json:"generation"`
	State         InstancePowerState `json:"state"`
	TaskID        string             `json:"task_id,omitempty"`
	SettledReason string             `json:"settled_reason,omitempty"`
	RequestedAt   time.Time          `json:"requested_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// BeginInstancePower saves a request before it is sent. It refuses while the
// instance's earlier request is pending, whoever recorded it. after is the
// generation the caller prepared the intent from, zero if there was no request;
// if another request was saved since, the intent is stale.
func (s *BoltStore) BeginInstancePower(intent InstancePowerIntent, after uint64) (InstancePowerRecord, error) {
	now := time.Now().UTC()
	next := InstancePowerRecord{InstancePowerIntent: intent, Generation: 1, State: InstancePowerPending, RequestedAt: now, UpdatedAt: now}
	next.KnownTasks = slices.Clone(intent.KnownTasks)
	if !next.valid() {
		return InstancePowerRecord{}, fmt.Errorf("%w: invalid instance power request", ErrInvalidRecord)
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucketIfNotExists(instancePowerBucket)
		if err != nil {
			return err
		}
		earlier, err := readInstancePower(bucket, intent.Provider, intent.InstanceID)
		if err != nil && !errors.Is(err, ErrInstancePowerNotFound) {
			return err
		}
		if earlier.State == InstancePowerPending {
			return ErrInstancePowerPending
		}
		if earlier.Generation != after {
			return ErrInstancePowerStale
		}
		next.Generation = earlier.Generation + 1
		return putInstancePower(bucket, next)
	})
	if err != nil {
		return InstancePowerRecord{}, err
	}
	return next, nil
}

// GetInstancePower returns the instance's latest power request.
func (s *BoltStore) GetInstancePower(provider, instanceID string) (InstancePowerRecord, error) {
	var record InstancePowerRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		record, err = readInstancePower(tx.Bucket(instancePowerBucket), provider, instanceID)
		return err
	})
	return record, err
}

// RecordInstancePowerTask saves the provider task of a pending request. A
// recorded task never changes.
func (s *BoltStore) RecordInstancePowerTask(current InstancePowerRecord, taskID string) (InstancePowerRecord, error) {
	return s.changeInstancePower(current, func(next *InstancePowerRecord) error {
		if next.TaskID != "" && next.TaskID != taskID {
			return ErrInstancePowerStale
		}
		next.TaskID = taskID
		return nil
	})
}

// SettleInstancePower records why a pending request can have no further
// effect, which allows the next one.
func (s *BoltStore) SettleInstancePower(current InstancePowerRecord, reason string) (InstancePowerRecord, error) {
	return s.changeInstancePower(current, func(next *InstancePowerRecord) error {
		next.State, next.SettledReason = InstancePowerSettled, reason
		return nil
	})
}

// changeInstancePower changes the request only while it is pending with the
// generation and binding the caller saw.
func (s *BoltStore) changeInstancePower(current InstancePowerRecord, change func(*InstancePowerRecord) error) (InstancePowerRecord, error) {
	var next InstancePowerRecord
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(instancePowerBucket)
		var err error
		if next, err = readInstancePower(bucket, current.Provider, current.InstanceID); err != nil {
			return err
		}
		if !next.sameRequest(current) {
			return ErrInstancePowerStale
		}
		if err := change(&next); err != nil {
			return err
		}
		next.UpdatedAt = time.Now().UTC()
		if !next.valid() {
			return fmt.Errorf("%w: invalid instance power request", ErrInvalidRecord)
		}
		return putInstancePower(bucket, next)
	})
	if err != nil {
		return InstancePowerRecord{}, err
	}
	return next, nil
}

func (r InstancePowerRecord) sameRequest(seen InstancePowerRecord) bool {
	return r.State == InstancePowerPending && r.Generation == seen.Generation && r.InstancePowerBinding == seen.InstancePowerBinding
}

func (r InstancePowerRecord) valid() bool {
	required := []string{r.Provider, r.InstanceID, r.Endpoint, r.InstanceName, r.AdapterID, r.EnvironmentID, r.Action, r.OperationID, r.StepID, r.Requester}
	if slices.ContainsFunc(append(required, r.KnownTasks...), invalidInstancePowerText) || len(r.KnownTasks) > maxInstancePowerTasks {
		return false
	}
	if r.Generation == 0 || r.RequestedAt.IsZero() || len(r.TaskID) > maxInstancePowerText {
		return false
	}
	if r.State == InstancePowerPending {
		return r.SettledReason == ""
	}
	return r.State == InstancePowerSettled && !invalidInstancePowerText(r.SettledReason)
}

func invalidInstancePowerText(value string) bool {
	return value == "" || len(value) > maxInstancePowerText
}

// instancePowerKey is unambiguous because a JSON array quotes both parts.
func instancePowerKey(provider, instanceID string) []byte {
	key, _ := json.Marshal([]string{provider, instanceID}) // Strings always encode.
	return key
}

func readInstancePower(bucket *bolt.Bucket, provider, instanceID string) (InstancePowerRecord, error) {
	if bucket == nil {
		return InstancePowerRecord{}, ErrInstancePowerNotFound
	}
	value := bucket.Get(instancePowerKey(provider, instanceID))
	if value == nil {
		return InstancePowerRecord{}, ErrInstancePowerNotFound
	}
	var record InstancePowerRecord
	if err := json.Unmarshal(value, &record); err != nil || !record.valid() {
		return InstancePowerRecord{}, fmt.Errorf("%w: invalid instance power request", ErrCorruptStore)
	}
	if record.Provider != provider || record.InstanceID != instanceID {
		return InstancePowerRecord{}, fmt.Errorf("%w: instance power request is stored under another instance", ErrCorruptStore)
	}
	return record, nil
}

func putInstancePower(bucket *bolt.Bucket, record InstancePowerRecord) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return bucket.Put(instancePowerKey(record.Provider, record.InstanceID), encoded)
}
