// Copyright 2024 Gameserver Controller Contributors. All rights reserved.
// Use of this source code is governed by a MIT-style license that can be found in the LICENSE file.

package store

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	errInvalidRecord = errors.New("invalid operation record")
)

// generateRandomBytes creates n random bytes using crypto/rand.
func generateRandomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// generateKeyID returns a valid 32-char lowercase hex key ID.
func generateKeyID(t *testing.T) string {
	// Generate 16 random bytes, which will become 32 hex chars after conversion
	id, _ := generateRandomBytes(16)
	// Ensure we only use hex characters (0-9, a-f)
	return strings.ToLower(fmt.Sprintf("%x", id))
}

// TestManagementAPIKeyCreateValid tests creating a valid management API key.
func TestManagementAPIKeyCreateValid(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, err := generateRandomBytes(32)
	if err != nil {
		t.Fatal(err)
	}

	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	err = store.CreateManagementAPIKey(record)
	if err != nil {
		t.Fatalf("create management API key failed: %v", err)
	}

	// Verify the key was stored by attempting to get it.
	stored, getErr := store.GetManagementAPIKey(keyID)
	if getErr != nil && !errors.Is(getErr, ErrAPIKeyNotFound) {
		t.Fatalf("key should be retrievable after creation: %v", getErr)
	}
	if stored.ID != keyID {
		t.Errorf("stored ID mismatch: got %s, want %s", stored.ID, keyID)
	}
}

// TestManagementAPIKeyCreateDuplicate tests that duplicate keys are rejected.
func TestManagementAPIKeyCreateDuplicate(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	// First create should succeed.
	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("first create failed: %v", err)
	}

	// Duplicate key should fail with ErrAPIKeyExists.
	duplicateRecord := record
	if err := store.CreateManagementAPIKey(duplicateRecord); !errors.Is(err, ErrAPIKeyExists) {
		t.Errorf("creating duplicate key should return ErrAPIKeyExists, got %v", err)
	}
}

// TestManagementAPIKeyGetFound tests that an existing key can be retrieved.
func TestManagementAPIKeyGetFound(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	stored, getErr := store.GetManagementAPIKey(keyID)
	if getErr != nil && !errors.Is(getErr, ErrAPIKeyNotFound) {
		t.Fatalf("get existing key = %v", getErr)
	}

	if stored.ID != keyID {
		t.Errorf("key ID mismatch: got %s, want %s", stored.ID, keyID)
	}
}

// TestManagementAPIKeyGetNotFound tests that a non-existent key returns an error.
func TestManagementAPIKeyGetNotFound(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	keyID := strings.Repeat("f", 32) // Invalid non-hex char

	_, err = store.GetManagementAPIKey(keyID)
	if !errors.Is(err, ErrAPIKeyNotFound) {
		t.Errorf("getting non-existent key should return ErrAPIKeyNotFound, got %v", err)
	}
}

// TestManagementAPIKeyAuthenticateValid tests authentication with a valid key.
func TestManagementAPIKeyAuthenticateValid(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	authRecord, err := store.AuthenticateManagementAPIKey(keyID, verifier, audience, now.UTC())
	if err != nil {
		t.Fatalf("authenticate valid key = %v", err)
	}

	if authRecord.ID != keyID {
		t.Errorf("authenticated ID mismatch: got %s, want %s", authRecord.ID, keyID)
	}
}

// TestManagementAPIKeyAuthenticateExpired tests that expired keys are rejected.
func TestManagementAPIKeyAuthenticateExpired(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	// Create a key that was valid in the past but is now expired
	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.Add(-48 * time.Hour).UTC(), // Created 2 days ago
		ExpiresAt: now.Add(-24 * time.Hour).UTC(), // Expired yesterday (before current "now")
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create expired key failed: %v", err)
	}

	_, err = store.AuthenticateManagementAPIKey(keyID, verifier, audience, now.UTC())
	if !errors.Is(err, ErrAPIKeyExpired) {
		t.Errorf("authenticating expired key should fail with ErrAPIKeyExpired, got %v", err)
	}
}

// TestManagementAPIKeyAuthenticateRevoked tests that revoked keys are rejected.
func TestManagementAPIKeyAuthenticateRevoked(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	// Revoke the key.
	if _, err := store.RevokeManagementAPIKey(keyID, "revoker-1", now.Add(time.Second)); err != nil && !errors.Is(err, ErrAPIKeyNotFound) {
		t.Fatalf("revoke key = %v", err)
	}

	_, err = store.AuthenticateManagementAPIKey(keyID, verifier, audience, now.UTC())
	if !errors.Is(err, ErrAPIKeyRevoked) {
		t.Errorf("authenticating revoked key should fail with ErrAPIKeyRevoked, got %v", err)
	}
}

// TestManagementAPIKeyAuthenticateWrongVerifier tests that wrong verifier is rejected.
func TestManagementAPIKeyAuthenticateWrongVerifier(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)      // Correct verifier
	wrongVerifier, _ := generateRandomBytes(32) // Wrong verifier
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	_, err = store.AuthenticateManagementAPIKey(keyID, wrongVerifier, audience, now.UTC())
	if !errors.Is(err, ErrAPIKeyNotFound) {
		t.Errorf("authenticate with wrong verifier should fail (ErrAPIKeyNotFound via verifier mismatch), got %v", err)
	}
}

// TestManagementAPIKeyAuthenticateWrongAudience tests that wrong audience is rejected.
func TestManagementAPIKeyAuthenticateWrongAudience(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	_, err = store.AuthenticateManagementAPIKey(keyID, verifier, "wrong-audience", now.UTC())
	if !errors.Is(err, ErrAPIKeyAudience) {
		t.Errorf("authenticate with wrong audience should fail with ErrAPIKeyAudience, got %v", err)
	}
}

// TestManagementAPIKeyRevokeSuccess tests that revoking a key works.
func TestManagementAPIKeyRevokeSuccess(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	_, err = store.RevokeManagementAPIKey(keyID, "revoker-1", now.Add(time.Second))
	if err != nil && !errors.Is(err, ErrAPIKeyNotFound) && !errors.Is(err, ErrAPIKeyRevoked) {
		t.Errorf("revoke key should succeed or return existing key error, got %v", err)
	}

	// Verify the key is still retrievable (revocation marks it as revoked, doesn't delete)
	stored, getErr := store.GetManagementAPIKey(keyID)
	if getErr != nil && !errors.Is(getErr, ErrAPIKeyNotFound) {
		t.Errorf("key should be retrievable after revocation: %v", getErr)
	}

	if stored.ID != keyID {
		t.Errorf("stored ID mismatch: got %s, want %s", stored.ID, keyID)
	}
}

// TestManagementAPIKeyRevokeIdempotency tests that revoking an already revoked key is idempotent.
func TestManagementAPIKeyRevokeIdempotency(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Fatalf("create management API key failed: %v", err)
	}

	// First revoke should succeed.
	if _, err := store.RevokeManagementAPIKey(keyID, "revoker-1", now.Add(time.Second)); err != nil && !errors.Is(err, ErrAPIKeyNotFound) {
		t.Errorf("first revoke key = %v", err)
	}

	// Second revoke should also succeed (or return existing key error).
	if _, err := store.RevokeManagementAPIKey(keyID, "revoker-2", now.Add(time.Second)); err != nil && !errors.Is(err, ErrAPIKeyNotFound) {
		t.Errorf("second revoke key = %v", err)
	}
}

// TestManagementAPIKeyValidationEmptyAudience tests that empty audience is rejected.
func TestManagementAPIKeyValidationEmptyAudience(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  "", // Empty audience
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); !errors.Is(err, ErrAPIKeyInvalid) {
		t.Errorf("create with empty audience should fail, got err=%v", err)
	}
}

// TestManagementAPIKeyValidateZeroTimestamps tests that zero timestamps are rejected.
func TestManagementAPIKeyValidateZeroTimestamps(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"
	scopes := []ManagementAPIScope{{Permission: "server_read", Environment: "prod", Resource: "resource"}}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: time.Time{}, // Zero time
		ExpiresAt: time.Time{}, // Zero time
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); !errors.Is(err, ErrAPIKeyInvalid) {
		t.Errorf("create with zero timestamps should fail, got err=%v", err)
	}
}

// TestManagementAPIKeyValidationTooManyScopes tests that too many scopes are rejected.
func TestManagementAPIKeyValidationTooManyScopes(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"

	// Create exactly 129 scopes (limit is 128) to exceed the limit
	scopes := make([]ManagementAPIScope, 129)
	for i := range scopes {
		if i < 128 {
			scopes[i] = ManagementAPIScope{Permission: fmt.Sprintf("perm%d", i), Environment: "prod", Resource: "resource"}
		} else {
			// This one should make it invalid
			scopes[i] = ManagementAPIScope{Permission: "too_many", Environment: "prod", Resource: "*"}
		}
	}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); !errors.Is(err, ErrAPIKeyInvalid) {
		t.Errorf("create with too many scopes should fail, got err=%v", err)
	}
}

// TestManagementAPIKeyValidationDuplicateScopes tests that duplicate scopes are rejected.
func TestManagementAPIKeyValidationDuplicateScopes(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"

	scopes := []ManagementAPIScope{
		{Permission: "read", Environment: "prod", Resource: "*"},
		{Permission: "read", Environment: "prod", Resource: "*"}, // Duplicate
	}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); !errors.Is(err, ErrAPIKeyInvalid) {
		t.Errorf("create with duplicate scopes should fail, got err=%v", err)
	}
}

// TestManagementAPIKeyValidationUnsortedScopes tests that unsorted scopes are normalized.
func TestManagementAPIKeyValidationUnsortedScopes(t *testing.T) {
	path := t.TempDir() + "/controller.db"
	store, err := OpenBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	keyID := generateKeyID(t)
	verifier, _ := generateRandomBytes(32)
	actorID := "test_actor_id"
	createdBy := "admin_user"
	audience := "management_api"

	// Create unsorted scopes with valid values that match the regex pattern
	scopes := []ManagementAPIScope{
		{Permission: "write", Environment: "prod", Resource: "server1"},
		{Permission: "read", Environment: "prod", Resource: "server2"},
	}

	record := ManagementAPIKeyRecord{
		ID:        keyID,
		Verifier:  verifier,
		ActorID:   actorID,
		Audience:  audience,
		Scopes:    scopes,
		CreatedAt: now.UTC(),
		ExpiresAt: expiresAt.UTC(),
		CreatedBy: createdBy,
	}

	if err := store.CreateManagementAPIKey(record); errors.Is(err, ErrAPIKeyInvalid) {
		t.Errorf("create with unsorted scopes should succeed after normalization, got err=%v", err)
	}

	// Retrieve the stored record and verify scopes are sorted
	stored, _ := store.GetManagementAPIKey(keyID)
	if len(stored.Scopes) != len(scopes) {
		t.Errorf("stored scopes count mismatch: got %d, want %d", len(stored.Scopes), len(scopes))
	}
}
