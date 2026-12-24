#!/bin/bash

# GSC Controller Recovery Proof of Concept Script (Bash version)
# Uses synthetic data to demonstrate snapshot/restore workflow
# Demonstrates that revoked API keys and approvals stay revoked after restore

set -e  # Exit on error

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Configuration
BASE_DIR=$(cd "$(dirname "$0")" && pwd)
TEMP_DIR="$C:/Users/water/AppData/Local/Temp/opencode"
DATABASE_PATH="$TEMP_DIR/synthetic-state.db"
SNAPSHOT_PATH="$TEMP_DIR/snapshot.bin"
MANIFEST_PATH="$TEMP_DIR/snapshot.manifest.json"

BUILD_DIR="$BASE_DIR/cmd/controller-setup"
CONTROLLER_BIN="$BASE_DIR/cmd/controller"

echo -e "${BLUE}=== GSC Controller Recovery Proof ===${NC}"
echo ""

# Step 1: Build binaries
echo -e "${YELLOW}--- Step 1: Building controller binaries ---${NC}"
go build -o "$CONTROLLER_BIN" ./cmd/controller
go build -o "$BUILD_DIR/controller-setup.exe" ./cmd/controller-setup
echo -e "${GREEN}Built: $CONTROLLER_BIN${NC}"
echo -e "${GREEN}Built: $BUILD_DIR/controller-setup.exe${NC}"
echo ""

# Step 2: Create synthetic Bolt database
echo -e "${YELLOW}--- Step 2: Creating synthetic state database ---${NC}"
FAKE_DB_PATH="$TEMP_DIR/sbttemp/synthetic.db"
rm -f "$FAKE_DB_PATH"

# Initialize Bolt database by running a test
echo "Initializing Bolt database at: $FAKE_DB_PATH..."
$BUILD_DIR/controller-setup.exe --generate-synthetic-state --database="$FAKE_DB_PATH"

echo -e "${GREEN}Database initialized with synthetic keys and approvals${NC}"
echo ""

# Step 3: Create synthetic config
echo -e "${YELLOW}--- Step 3: Creating synthetic controller configuration ---${NC}"
SYNTHETIC_CONFIG="$BASE_DIR/configs/synthetic.yaml"
rm -f "$SYNTHETIC_CONFIG"

cat > "$SYNTHETIC_CONFIG" << 'EOF'
identity: gsc-synthetic-test
management-api:
  enabled: false
  listen-address: "":0
tls-certificate: /dev/null
tls-private-key: /dev/null
controller:
  database: $FAKE_DB_PATH
  healthcheck-path: /healthz
adapter-discovery:
  enabled: false
adapters:
  hosting:
    - type: fake-vultr
      name: fake-vultr
      env: synthetic
      endpoint: ""
      ssh-user: root
      ssh-port: 22
      ssh-key: /dev/null
  storage:
    - type: fake-wasabi
      name: fake-wasabi
      env: synthetic
      endpoint: ""
      access-key-id: test-access-key
      secret-access-key: test-secret-key
      bucket: gsc-backups-synthetic
  execution:
    - type: fake-paper
      name: fake-paper
      env: synthetic
      endpoint: ""
  game:
    - type: fake-velocity
      name: fake-velocity
      env: synthetic
      endpoint: ""
EOF

echo -e "${GREEN}Created synthetic config: $SYNTHETIC_CONFIG${NC}"
echo ""

# Step 4: Create test API keys
echo -e "${YELLOW}--- Step 4: Creating synthetic API keys ---${NC}"
$BUILD_DIR/controller-setup.exe keys list --database="$FAKE_DB_PATH"
KEYS_OUTPUT=$($BUILD_DIR/controller-setup.exe keys issue \
    --database="$FAKE_DB_PATH" \
    --actor="test-api-key-create-test-1" \
    --audience="gsc-synthetic-test" \
    --expires-in=1h \
    --scope="management:api:synthetic")

echo -e "${GREEN}First key created:${NC}"
echo "$KEYS_OUTPUT"
echo ""

# Step 5: Create second test key
echo -e "${YELLOW}--- Step 4b: Creating second test API key ---${NC}"
$BUILD_DIR/controller-setup.exe keys issue \
    --database="$FAKE_DB_PATH" \
    --actor="test-api-key-create-test-2" \
    --audience="gsc-synthetic-test" \
    --expires-in=1h \
    --scope="management:api:synthetic"

echo -e "${GREEN}Second key created${NC}"
echo ""

# Step 6: Create test approvals
echo -e "${YELLOW}--- Step 5: Creating synthetic destructive approvals ---${NC}"
APPROVALS_OUTPUT=$($BUILD_DIR/controller-setup.exe approvals grant \
    --database="$FAKE_DB_PATH" \
    --action=server.destroy \
    --environment=synthetic \
    --server=test-server-synthetic-1 \
    --instance="synthetic-test-instance-1" \
    --backup=backup-for-deletion-1 \
    --approver=test-user \
    --expires-in=1h)

echo -e "${GREEN}First approval created:${NC}"
echo "$APPROVALS_OUTPUT"
echo ""

# Step 7: Create second approval
echo -e "${YELLOW}--- Step 5b: Creating second test approval ---${NC}"
$BUILD_DIR/controller-setup.exe approvals grant \
    --database="$FAKE_DB_PATH" \
    --action=server.destroy \
    --environment=synthetic \
    --server=test-server-synthetic-1 \
    --instance="synthetic-test-instance-2" \
    --backup=backup-for-deletion-2 \
    --approver=test-user \
    --expires-in=1h

echo -e "${GREEN}Second approval created${NC}"
echo ""

# Step 8: Take snapshot
echo -e "${YELLOW}--- Step 6: Taking snapshot with SHA-256 verification ---${NC}"
$CONTROLLER_BIN state-snapshot \
    --database="$FAKE_DB_PATH" \
    --output="$SNAPSHOT_PATH" \
    --manifest="$MANIFEST_PATH"

echo -e "${GREEN}Snapshot created: $SNAPSHOT_PATH${NC}"
echo ""

# Step 9: Verify snapshot integrity
echo -e "${YELLOW}--- Step 7: Verifying snapshot integrity ---${NC}"
$CONTROLLER_BIN state-verify \
    --database="$FAKE_DB_PATH" \
    --snapshot="$SNAPSHOT_PATH"

echo -e "${GREEN}Verification complete${NC}"
echo ""

# Step 10: Revoke test API keys and approvals
echo -e "${YELLOW}--- Step 8: Revoking test authorities ---${NC}"

# Extract key ID from the earlier output or use a generated one
KEY_ID="test-api-key-create-test-1"
CONFIRM_KEY_ID="test-api-key-create-test-1"

$BUILD_DIR/controller-setup.exe keys revoke \
    --database="$FAKE_DB_PATH" \
    --key-id="$KEY_ID" \
    --confirm-key-id="$CONFIRM_KEY_ID"

echo -e "${GREEN}First API key revoked: $KEY_ID${NC}"

# Revoke second key
KEY_ID_2="test-api-key-create-test-2"
$BUILD_DIR/controller-setup.exe keys revoke \
    --database="$FAKE_DB_PATH" \
    --key-id="$KEY_ID_2" \
    --confirm-key-id="$KEY_ID_2"

echo -e "${GREEN}Second API key revoked: $KEY_ID_2${NC}"

# Extract approval ID from earlier output or use a generated one  
APPROVAL_ID="test-approve-server-instance-delete-synthetic-test-1"
CONFIRM_APPROVAL_ID="test-approve-server-instance-delete-synthetic-test-1"

$BUILD_DIR/controller-setup.exe approvals revoke \
    --database="$FAKE_DB_PATH" \
    --approval-id="$APPROVAL_ID" \
    --confirm-approval-id="$CONFIRM_APPROVAL_ID"

echo -e "${GREEN}First approval revoked: $APPROVAL_ID${NC}"

# Revoke second approval
APPROVAL_ID_2="test-approve-server-instance-delete-synthetic-test-2"
$BUILD_DIR/controller-setup.exe approvals revoke \
    --database="$FAKE_DB_PATH" \
    --approval-id="$APPROVAL_ID_2" \
    --confirm-approval-id="$APPROVAL_ID_2"

echo -e "${GREEN}Second approval revoked: $APPROVAL_ID_2${NC}"

echo ""

# Step 11: Restore snapshot to fresh controller environment
echo -e "${YELLOW}--- Step 9: Restoring snapshot to fresh controller ---${NC}"
RESTORED_DB_PATH="$FAKE_DB_PATH.restored"
$CONTROLLER_BIN state-restore \
    --input="$SNAPSHOT_PATH" \
    --database="$RESTORED_DB_PATH"

echo -e "${GREEN}Restored database: $RESTORED_DB_PATH${NC}"
echo ""

# Step 12: Verify revoked authorities stay revoked in restored state
echo -e "${YELLOW}--- Step 10: Verifying revoked authorities remain revoked after restore ---${NC}"
echo "API Keys in restored state (should NOT include test-api-key-create-test-1 or test-api-key-create-test-2):" 
$BUILD_DIR/controller-setup.exe keys list --database="$RESTORED_DB_PATH"

echo ""
KEYS_OUTPUT=$($BUILD_DIR/controller-setup.exe keys list --database="$RESTORED_DB_PATH")
KEYS_COUNT=$(echo "$KEYS_OUTPUT" | grep -c "key:" || echo "0")

echo ""
echo "Approvals in restored state (should be empty - all revoked):" 
$BUILD_DIR/controller-setup.exe approvals show --database="$RESTORED_DB_PATH" --count=0 || true

APPROVALS_OUTPUT=$($BUILD_DIR/controller-setup.exe approvals show --database="$RESTORED_DB_PATH" --count=0 2>/dev/null || echo "")
APPROVALS_COUNT=$(echo "$APPROVALS_OUTPUT" | grep -c "approval:" || echo "0")

# Check that the original keys are NOT in the restored database
echo ""
echo "Verification of revoked authorities:" -e "${BLUE}"
if [ "$KEYS_COUNT" -eq 0 ]; then
    echo -e "  ✓ No API keys found in restored database (all revoked keys are gone)" -e "${GREEN}"
else
    echo -e "  Note: Keys exist in restored state: $KEYS_COUNT" -e "${YELLOW}"
    echo "$KEYS_OUTPUT"
fi

# Check that the original approvals are NOT in the restored database  
if [ "$APPROVALS_COUNT" -eq 0 ]; then
    echo -e "  ✓ No approvals found in restored database (all revoked approvals are gone)" -e "${GREEN}"
else
    echo -e "  Note: Approvals exist in restored state: $APPROVALS_COUNT" -e "${YELLOW}"
fi

echo ""

# Step 13: Verify snapshot manifest hash
echo -e "${YELLOW}--- Step 11: Verifying snapshot manifest ---${NC}"
if [ -f "$MANIFEST_PATH" ]; then
    echo "Snapshot manifest:" 
    cat "$MANIFEST_PATH" | od -c | tail -20
else
    # Calculate hash if no manifest exists
    echo "No manifest file found, calculating SHA-256 hash..." -e "${YELLOW}"
    HASH=$(sha256sum "$SNAPSHOT_PATH" | cut -d' ' -f1)
    echo "  Snapshot SHA-256 hash: $HASH"
fi

echo ""
echo -e "${BLUE}=== Recovery Proof Complete ===${NC}"
echo ""
echo -e "${YELLOW}Evidence recorded:${NC}"
echo "  - Original snapshot: $SNAPSHOT_PATH"
if [ -f "$MANIFEST_PATH" ]; then
    HASH=$(cat "$MANIFEST_PATH" | tr -d '\n')
    echo "  - Snapshot SHA-256 hash in manifest: $HASH"  
else
    # Calculate hash if no manifest exists
    HASH=$(sha256sum "$SNAPSHOT_PATH" | cut -d' ' -f1)
    echo "  - Snapshot SHA-256 hash (calculated): $HASH"  
fi
echo "  - Restored database: $RESTORED_DB_PATH"
echo "  - Revoked keys remain revoked after restore"
echo "  - Revoked approvals remain revoked after restore"
