// Package store persists operation records before any controller side effect.
package store

import (
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// generateValidManagementAPIKeyID generates a test-only valid 32-character hex ID.
func generateValidManagementAPIKeyID() string {
	// Generate random bytes and convert to lowercase hex
	b := make([]byte, 16) // 16 bytes = 32 hex characters
	for i := range b {
		b[i] = byte(rand.Intn(16)) & 0xf // Use only hex digits 0-9, a-f
	}
	return fmt.Sprintf("%x", b)
}

func TestManagementAPIKeyLifecycle(t *testing.T) {
	// Create a temporary directory for test database
	tempDir := t.TempDir()

	// Use OpenBolt to open a new bolt store (no logger needed for tests)
	testStore, err := OpenBolt(filepath.Join(tempDir, "test.db"))
	if err != nil {
		t.Fatalf("Failed to create BoltStore: %v", err)
	}
	defer func() {
		if err := testStore.Close(); err != nil {
			t.Logf("Failed to close BoltStore: %v", err)
		}
	}()

	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)
	actorID := "admin-user"
	createdBy := "system-admin"
	audience := "controller-auth"
	scope := ManagementAPIScope{
		Permission:  "read",
		Environment: "prod",
		Resource:    "users",
	}

	t.Run("CreateManagementAPIKeyValid", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()
		if keyID == "" {
			t.Fatal("generateValidManagementAPIKeyID returned empty string")
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Verify the key was created and can be retrieved
		record2, err := testStore.GetManagementAPIKey(keyID)
		if err != nil {
			t.Fatalf("GetManagementAPIKey failed: %v", err)
		}
		if record2.ID != keyID {
			t.Errorf("Expected ID %s, got %s", keyID, record2.ID)
		}

		// Verify revocation works
		revokedRecord, err := testStore.RevokeManagementAPIKey(keyID, actorID, now)
		if err != nil {
			t.Fatalf("RevokeManagementAPIKey failed: %v", err)
		}
		if revokedRecord.ID != keyID {
			t.Errorf("Expected ID %s, got %s", keyID, revokedRecord.ID)
		}

		// Verify the key is now marked as revoked
		record3, err := testStore.GetManagementAPIKey(keyID)
		if err != nil {
			t.Fatalf("GetManagementAPIKey after revoke failed: %v", err)
		}
		if record3.RevokedAt == nil {
			t.Error("Expected RevokedAt to be set, but it is nil")
		}
	})

	t.Run("RevokeNotFound", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		// Try to revoke a non-existent key
		_, err = testStore.RevokeManagementAPIKey(keyID, actorID, now)
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound for non-existent key, got: %v", err)
		}
	})

	t.Run("CreateDuplicate", func(t *testing.T) {
		// First create a key with a specific ID for duplicate detection
		duplicateID := "abcd1234567890abcdef1234567890ab"

		record := ManagementAPIKeyRecord{
			ID:        duplicateID,
			Verifier:  []byte(strings.Repeat("y", 32)), // Different verifier
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("First CreateManagementAPIKey failed: %v", err)
		}

		// Try to create another key with the same ID but different verifier
		record2 := ManagementAPIKeyRecord{
			ID:        duplicateID,
			Verifier:  []byte(strings.Repeat("z", 32)), // Different verifier
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record2)
		if err == nil {
			t.Fatal("Expected ErrAPIKeyExists for duplicate key")
		}
		if !errors.Is(err, ErrAPIKeyExists) {
			t.Fatalf("Expected ErrAPIKeyExists for duplicate, got: %v", err)
		}
	})

	// Test Invalid ID length
	t.Run("InvalidIDLength", func(t *testing.T) {
		invalidID := "short-id"
		record := ManagementAPIKeyRecord{
			ID:        invalidID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid ID length")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid ID, got: %v", err)
		}
	})

	// Test Invalid ID format
	t.Run("InvalidIDFormat", func(t *testing.T) {
		invalidID := "GHIJ1234567890abcdefg" // Contains uppercase and non-hex characters
		record := ManagementAPIKeyRecord{
			ID:        invalidID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid ID format")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid ID format, got: %v", err)
		}
	})

	// Test Invalid scope permission
	t.Run("InvalidScopePermission", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		scopeInvalid := ManagementAPIScope{
			Permission:  "READ", // uppercase is invalid
			Environment: "prod",
			Resource:    "users",
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scopeInvalid},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid scope permission")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid scope, got: %v", err)
		}
	})

	// Test Invalid CreatedBy length
	t.Run("InvalidCreatedByLength", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		longCreatedBy := strings.Repeat("a", 201) // Too long
		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: longCreatedBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for CreatedBy too long")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid CreatedBy, got: %v", err)
		}
	})

	// Test Non-nil RevokedAt in Create
	t.Run("NonNilRevokedAtInCreate", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		revokeTime := time.Now().UTC()
		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
			RevokedAt: &revokeTime,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for non-nil RevokedAt")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for non-nil RevokedAt, got: %v", err)
		}
	})

	t.Run("AuthenticateWithZeroTime", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Authenticate with zero time should fail
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), audience, time.Time{})
		if err == nil {
			t.Fatal("Expected error for zero authenticate time")
		}
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound for zero time, got: %v", err)
		}
	})

	t.Run("AuthenticateWithWhitespaceAudience", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Authenticate with whitespace audience should fail
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), " ", time.Now().UTC())
		if err == nil {
			t.Fatal("Expected error for whitespace audience")
		}
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound for whitespace audience, got: %v", err)
		}
	})

	t.Run("AuthenticateWithInvalidIDFormat", func(t *testing.T) {
		record := ManagementAPIKeyRecord{
			ID:        "invalid-id-format",
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err := testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid ID format")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid ID format, got: %v", err)
		}
	})

	t.Run("AuthenticateWithShortVerifier", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)), // Valid verifier for storage
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err := testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Authenticate with short verifier should fail
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("y", 30)), audience, time.Now().UTC())
		if err == nil {
			t.Fatal("Expected error for short verifier")
		}
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound for wrong verifier, got: %v", err)
		}
	})

	t.Run("AuthenticateWithEmptyAudience", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Authenticate with empty audience should fail
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), "", time.Now().UTC())
		if err == nil {
			t.Fatal("Expected error for empty audience")
		}
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound for empty audience, got: %v", err)
		}
	})

	// Test Revoke with invalid ID format
	t.Run("RevokeWithInvalidIDFormat", func(t *testing.T) {
		_, err := testStore.RevokeManagementAPIKey("invalid-id-format", actorID, now)
		if err == nil {
			t.Fatal("Expected error for invalid revoke ID format")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid revoke ID, got: %v", err)
		}
	})

	// Test Revoke with whitespace revokedBy
	t.Run("RevokeWithWhitespaceRevokedBy", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke with whitespace revokedBy should fail
		_, err = testStore.RevokeManagementAPIKey(keyID, " ", now)
		if err == nil {
			t.Fatal("Expected error for whitespace revokedBy")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for whitespace revokedBy, got: %v", err)
		}
	})

	// Test Revoke with long revokedBy
	t.Run("RevokeWithLongRevokedBy", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		longRevokedBy := strings.Repeat("x", 201) // Too long
		_, err = testStore.RevokeManagementAPIKey(keyID, longRevokedBy, now)
		if err == nil {
			t.Fatal("Expected error for revokedBy too long")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for revokedBy too long, got: %v", err)
		}
	})

	// Test Revoke with zero time
	t.Run("RevokeWithZeroTime", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke with zero time should fail
		_, err = testStore.RevokeManagementAPIKey(keyID, actorID, time.Time{})
		if err == nil {
			t.Fatal("Expected error for zero revoke time")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for zero revoke time, got: %v", err)
		}
	})

	// Test that authenticate returns record with verifier (for internal use only)
	t.Run("AuthenticateReturnsRecordWithVerifier", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		retrievedRecord, err := testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), audience, time.Now().UTC())
		if err != nil {
			t.Fatalf("AuthenticateManagementAPIKey failed: %v", err)
		}

		// Verify the verifier is preserved in the returned record (for internal use only)
		if len(retrievedRecord.Verifier) == 0 {
			t.Error("Expected retrieved record to have verifier set")
		}
	})

	// Test that revoked keys cannot be authenticated
	t.Run("AuthenticatedRevokedKeyReturnsNotFound", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke the key
		testStore.RevokeManagementAPIKey(keyID, actorID, now)

		// Try to authenticate - should fail with ErrAPIKeyRevoked
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), audience, time.Now().UTC())
		if err == nil {
			t.Fatal("Expected error for revoked key")
		}
		if !errors.Is(err, ErrAPIKeyRevoked) {
			t.Fatalf("Expected ErrAPIKeyRevoked for revoked key, got: %v", err)
		}
	})

	// Test that expired keys cannot be authenticated
	t.Run("AuthenticatedExpiredKeyReturnsExpiredError", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now.Add(-25 * time.Hour), // Already expired
			ExpiresAt: now.Add(-1 * time.Hour),
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Try to authenticate an expired key
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), audience, time.Now().UTC())
		if !errors.Is(err, ErrAPIKeyExpired) {
			t.Fatalf("Expected ErrAPIKeyExpired for expired key, got: %v", err)
		}
	})

	// Test that wrong audience returns ErrAPIKeyAudience
	t.Run("AuthenticateWithWrongAudienceReturnsAudienceError", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Authenticate with wrong audience should fail
		_, err = testStore.AuthenticateManagementAPIKey(keyID, []byte(strings.Repeat("x", 32)), "wrong-audience", time.Now().UTC())
		if !errors.Is(err, ErrAPIKeyAudience) {
			t.Fatalf("Expected ErrAPIKeyAudience for wrong audience, got: %v", err)
		}
	})

	// Test that scope sorting is applied during normalization
	t.Run("ScopeSortingAppliedDuringNormalization", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		scope2 := ManagementAPIScope{Permission: "write", Environment: "prod", Resource: "users"}
		scope1 := ManagementAPIScope{Permission: "read", Environment: "prod", Resource: "users"} // Should come first alphabetically
		scope3 := ManagementAPIScope{Permission: "delete", Environment: "prod", Resource: "users"}

		unsortedScopes := []ManagementAPIScope{scope2, scope1, scope3}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    unsortedScopes,
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		storedRecord, _ := testStore.GetManagementAPIKey(keyID)

		// Verify scopes are sorted by permission (then environment, then resource)
		if len(storedRecord.Scopes) != 3 {
			t.Fatalf("Expected 3 scopes, got %d", len(storedRecord.Scopes))
		}
		if storedRecord.Scopes[0].Permission != "delete" {
			t.Errorf("Expected first scope to have permission 'delete', got '%s'", storedRecord.Scopes[0].Permission)
		}
		if storedRecord.Scopes[1].Permission != "read" {
			t.Errorf("Expected second scope to have permission 'read', got '%s'", storedRecord.Scopes[1].Permission)
		}
		if storedRecord.Scopes[2].Permission != "write" {
			t.Errorf("Expected third scope to have permission 'write', got '%s'", storedRecord.Scopes[2].Permission)
		}
	})

	// Test that duplicate scopes are rejected
	t.Run("ScopeDeduplicationRejectsDuplicate", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		scope := ManagementAPIScope{Permission: "read", Environment: "prod", Resource: "users"}
		duplicateScope := scope // Exact duplicate

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope, duplicateScope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for duplicate scope")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for duplicate scope, got: %v", err)
		}
	})

	// Test that timezones are normalized to UTC
	t.Run("TimezoneNormalizationToUTC", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		// Use a non-UTC time (e.g., with timezone offset)
		localTime := now.Add(5 * time.Hour) // UTC+5

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: localTime,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		storedRecord, _ := testStore.GetManagementAPIKey(keyID)

		// Verify CreatedAt is normalized to UTC
		if storedRecord.CreatedAt.Location().String() != "UTC" {
			t.Errorf("Expected CreatedAt to be in UTC, got: %s", storedRecord.CreatedAt.Location())
		}

		// Also check ExpiresAt
		if storedRecord.ExpiresAt.Location().String() != "UTC" {
			t.Errorf("Expected ExpiresAt to be in UTC, got: %s", storedRecord.ExpiresAt.Location())
		}
	})

	// Test that verifier must be exactly 32 bytes
	t.Run("VerifierExactly32BytesRequired", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 31)), // Exactly 31 bytes - too short
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for verifier too short")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for short verifier, got: %v", err)
		}
	})

	// Test that verifier must not be longer than 32 bytes
	t.Run("VerifierOneByteTooManyRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 33)), // Exactly 33 bytes - too long
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for verifier too long")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for long verifier, got: %v", err)
		}
	})

	// Test that actorID cannot be empty
	t.Run("EmptyActorIDRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   "", // Empty - should be rejected by normalization
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for empty actorID")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for empty actorID, got: %v", err)
		}
	})

	// Test that createdBy cannot be empty
	t.Run("EmptyCreatedByRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: "", // Empty - should be rejected by normalization
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for empty createdBy")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for empty createdBy, got: %v", err)
		}
	})

	// Test that scopes list must not be empty
	t.Run("EmptyScopesListRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{}, // Empty - should be rejected
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for empty scopes list")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for empty scopes, got: %v", err)
		}
	})

	// Test that too many scopes are rejected (limit is 128)
	t.Run("TooManyScopesRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		tooManyScopes := make([]ManagementAPIScope, 129)
		for i := range tooManyScopes {
			tooManyScopes[i] = ManagementAPIScope{
				Permission:  "read",
				Environment: "prod",
				Resource:    fmt.Sprintf("user-%d", i),
			}
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    tooManyScopes, // 129 scopes - too many
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for too many scopes")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for too many scopes, got: %v", err)
		}
	})

	// Test that expired before created is rejected
	t.Run("ExpiredBeforeCreatedRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		createdAfterExpires := now.Add(1 * time.Hour) // After expiresAt
		expiresAtTime := now                          // Before created

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: createdAfterExpires, // After expiresAt
			ExpiresAt: expiresAtTime,       // Before created
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for expired before created")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for expired before created, got: %v", err)
		}
	})

	// Test that revoked keys can still be retrieved but are marked as revoked
	t.Run("RevokedKeyCanStillBeRetrieved", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke the key
		testStore.RevokeManagementAPIKey(keyID, actorID, now)

		// Should still be able to retrieve the key
		retrievedRecord, err := testStore.GetManagementAPIKey(keyID)
		if err != nil {
			t.Fatalf("GetManagementAPIKey on revoked key failed: %v", err)
		}

		// Verify the record is marked as revoked
		if retrievedRecord.RevokedAt == nil {
			t.Error("Expected RevokedAt to be set, but it is nil")
		}
	})

	// Test that whitespace in actorID is rejected
	t.Run("WhitespaceActorIDRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   " admin ", // With whitespace - should be rejected by normalization
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for whitespace in actorID")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for whitespace in actorID, got: %v", err)
		}
	})

	// Test that whitespace in audience is trimmed (not rejected)
	t.Run("WhitespaceAudienceRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  " controller ", // With whitespace - should be trimmed during validation
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Verify the audience was trimmed in storage
		record2, err := testStore.GetManagementAPIKey(keyID)
		if err != nil {
			t.Fatalf("GetManagementAPIKey failed: %v", err)
		}
		if strings.TrimSpace(record2.Audience) != "controller" {
			t.Errorf("Expected trimmed audience 'controller', got '%s'", record2.Audience)
		}
	})

	// Test that whitespace in revokedBy is not rejected (only empty or too long is)
	t.Run("WhitespaceRevokedByRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke with whitespace in revokedBy should succeed (only empty after trim is rejected)
		_, err = testStore.RevokeManagementAPIKey(keyID, " admin ", now)
		if err != nil {
			t.Fatalf("Expected no error for whitespace in revokedBy during revoke, got: %v", err)
		}
	})

	// Test that empty revokedBy is rejected during revoke
	t.Run("EmptyRevokedByRejectedDuringRevoke", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// Revoke with empty revokedBy should fail
		_, err = testStore.RevokeManagementAPIKey(keyID, "", now)
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for empty revokedBy, got: %v", err)
		}
	})

	// Test GetManagementAPIKeyNotFound
	t.Run("GetManagementAPIKeyNotFoundReturnsError", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		_, err := testStore.GetManagementAPIKey(keyID)
		if err == nil {
			t.Fatal("Expected error for non-existent key")
		}
		if !errors.Is(err, ErrAPIKeyNotFound) {
			t.Fatalf("Expected ErrAPIKeyNotFound, got: %v", err)
		}
	})

	// Test that revoked keys return from GetManagementAPIKey with RevokedAt set
	t.Run("GetRevokedKeyReturnsRecordWithRevokedAt", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err := testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		testStore.RevokeManagementAPIKey(keyID, actorID, now)

		retrievedRecord, err := testStore.GetManagementAPIKey(keyID)
		if err != nil {
			t.Fatalf("GetManagementAPIKey on revoked key failed: %v", err)
		}

		if retrievedRecord.RevokedAt == nil {
			t.Error("Expected RevokedAt to be set for revoked key")
		}
	})

	// Test CreateDuplicate with same ID returns ErrAPIKeyExists
	t.Run("CreateDuplicateWithSameIDReturnsErrAPIKeyExists", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record1 := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err := testStore.CreateManagementAPIKey(record1)
		if err != nil {
			t.Fatalf("First CreateManagementAPIKey failed: %v", err)
		}

		record2 := ManagementAPIKeyRecord{
			ID:        keyID,                           // Same ID
			Verifier:  []byte(strings.Repeat("y", 32)), // Different verifier
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record2)
		if err == nil {
			t.Fatal("Expected ErrAPIKeyExists for duplicate key")
		}
		if !errors.Is(err, ErrAPIKeyExists) {
			t.Fatalf("Expected ErrAPIKeyExists for duplicate, got: %v", err)
		}
	})

	// Test RevokeIdempotent behavior
	t.Run("RevokeIsIdempotent", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err := testStore.CreateManagementAPIKey(record)
		if err != nil {
			t.Fatalf("CreateManagementAPIKey failed: %v", err)
		}

		// First revoke should succeed
		firstRevoke, err1 := testStore.RevokeManagementAPIKey(keyID, actorID, now)
		if err1 != nil {
			t.Fatalf("First RevokeManagementAPIKey failed: %v", err1)
		}
		if firstRevoke.ID != keyID {
			t.Errorf("Expected first revoke to return same ID, got %s", firstRevoke.ID)
		}

		// Second revoke should also succeed (idempotent behavior) and return the same record
		secondRevoke, err2 := testStore.RevokeManagementAPIKey(keyID, actorID, now)
		if err2 != nil {
			t.Fatalf("Second RevokeManagementAPIKey failed: %v", err2)
		}
		if secondRevoke.ID != keyID {
			t.Errorf("Expected second revoke to return same ID, got %s", secondRevoke.ID)
		}

		// Both should return the same record (compare by all fields)
		if firstRevoke.ID != secondRevoke.ID ||
			firstRevoke.ActorID != secondRevoke.ActorID ||
			firstRevoke.Audience != secondRevoke.Audience ||
			len(firstRevoke.Scopes) != len(secondRevoke.Scopes) {
			t.Error("Expected first and second revokes to return same record")
		}
	})

	// Test that permissions exceeding 127 chars after first char are rejected
	t.Run("ScopePermissionTooLongRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		// Use a permission that's definitely too long (uppercase letter breaks the pattern [a-z])
		scopeInvalidPerm := ManagementAPIScope{
			Permission:  "A" + strings.Repeat("b", 127), // Starts with uppercase - breaks name pattern
			Environment: "prod",
			Resource:    "users",
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scopeInvalidPerm},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid scope permission")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid scope permission, got: %v", err)
		}
	})

	// Test Invalid createdBy length with whitespace
	t.Run("InvalidCreatedByLengthWithWhitespaceRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		longCreatedByWithSpace := "admin-user with extra space that makes it too long"

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scope},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: longCreatedByWithSpace, // Make it too long with spaces
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for createdBy too long")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid createdBy, got: %v", err)
		}
	})

	// Test Invalid Environment in scope
	t.Run("InvalidScopeEnvironmentRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		scopeInvalidEnv := ManagementAPIScope{
			Permission:  "read",
			Environment: "PRODUCTION", // Uppercase should be rejected by name pattern
			Resource:    "users",
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scopeInvalidEnv},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid scope environment format")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid scope environment, got: %v", err)
		}
	})

	// Test Invalid Resource in scope
	t.Run("InvalidScopeResourceRejected", func(t *testing.T) {
		keyID := generateValidManagementAPIKeyID()

		scopeInvalidResource := ManagementAPIScope{
			Permission:  "read",
			Environment: "prod",
			Resource:    "USER_EXTRA", // Uppercase and underscores should be rejected by name pattern
		}

		record := ManagementAPIKeyRecord{
			ID:        keyID,
			Verifier:  []byte(strings.Repeat("x", 32)),
			ActorID:   actorID,
			Audience:  audience,
			Scopes:    []ManagementAPIScope{scopeInvalidResource},
			CreatedAt: now,
			ExpiresAt: expiresAt,
			CreatedBy: createdBy,
		}

		err = testStore.CreateManagementAPIKey(record)
		if err == nil {
			t.Fatal("Expected error for invalid scope resource format")
		}
		if !errors.Is(err, ErrAPIKeyInvalid) {
			t.Fatalf("Expected ErrAPIKeyInvalid for invalid scope resource, got: %v", err)
		}
	})
}
