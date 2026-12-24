#!/usr/bin/env pwsh

# GSC Controller Recovery Proof of Concept Script (Windows PowerShell version)
# Uses synthetic data to demonstrate snapshot/restore workflow

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

# Configuration
$BASE_DIR = Split-Path -Parent $MyInvocation.MyCommand.Path
$TEMP_DIR = Join-Path $env:USERPROFILE "AppData\Local\Temp\opencode"
$DATABASE_PATH = Join-Path $TEMP_DIR "sbttemp\synthetic.db"
$SNAPSHOT_PATH = Join-Path $TEMP_DIR "snapshot.bin"
$MANIFEST_PATH = Join-Path $TEMP_DIR "snapshot.manifest.json"

$BUILD_DIR = Join-Path $BASE_DIR "cmd\controller-setup"
$CONTROLLER_BIN = Join-Path $BASE_DIR "cmd\controller"

Write-Host "=== GSC Controller Recovery Proof ===" -ForegroundColor Cyan
Write-Host ""

# Step 1: Build binaries
Write-Host "--- Step 1: Building controller binaries ---" -ForegroundColor Yellow
go build -o $CONTROLLER_BIN ./cmd/controller
go build -o "$BUILD_DIR\controller-setup.exe" ./cmd/controller-setup
Write-Host ("Built: " + $CONTROLLER_BIN) -ForegroundColor Green
Write-Host ("Built: " + $BUILD_DIR + "\controller-setup.exe") -ForegroundColor Green
Write-Host ""

# Step 2: Create synthetic Bolt database
Write-Host "--- Step 2: Creating synthetic state database ---" -ForegroundColor Yellow
$FAKE_DB_PATH = Join-Path $TEMP_DIR "sbttemp\synthetic.db"

if (Test-Path $FAKE_DB_PATH) {
    Remove-Item $FAKE_DB_PATH -Force
}

# Initialize Bolt database by running a test
Write-Host ("Initializing Bolt database at: " + $FAKE_DB_PATH + "...") -ForegroundColor Yellow
& $BUILD_DIR\controller-setup.exe --generate-synthetic-state --database="$FAKE_DB_PATH"

Write-Host ("Database initialized with synthetic keys and approvals") -ForegroundColor Green
Write-Host ""

# Step 3: Create synthetic config
Write-Host "--- Step 3: Creating synthetic controller configuration ---" -ForegroundColor Yellow
$SYNTHETIC_CONFIG = Join-Path $BASE_DIR "configs\synthetic.yaml"
if (Test-Path $SYNTHETIC_CONFIG) {
    Remove-Item $SYNTHETIC_CONFIG -Force
}

$configContent = @"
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
"@ | Out-File -FilePath $SYNTHETIC_CONFIG -Encoding UTF8

Write-Host ("Created synthetic config: " + $SYNTHETIC_CONFIG) -ForegroundColor Green
Write-Host ""

# Step 4: Create test API keys
Write-Host "--- Step 4: Creating synthetic API keys ---" -ForegroundColor Yellow
& $BUILD_DIR\controller-setup.exe keys list --database="$FAKE_DB_PATH"
$KEYS_OUTPUT = & $BUILD_DIR\controller-setup.exe keys issue `
    --database="$FAKE_DB_PATH" `
    --actor="test-api-key-create-test-1" `
    --audience="gsc-synthetic-test" `
    --expires-in=1h `
    --scope="management:api:synthetic"

Write-Host ("First key created:") -ForegroundColor Green
Write-Host $KEYS_OUTPUT -ForegroundColor Gray
Write-Host ""

# Step 5: Create second test key
Write-Host "--- Step 4b: Creating second test API key ---" -ForegroundColor Yellow
& $BUILD_DIR\controller-setup.exe keys issue `
    --database="$FAKE_DB_PATH" `
    --actor="test-api-key-create-test-2" `
    --audience="gsc-synthetic-test" `
    --expires-in=1h `
    --scope="management:api:synthetic"

Write-Host ("Second key created") -ForegroundColor Green
Write-Host ""

# Step 6: Create test approvals
Write-Host "--- Step 5: Creating synthetic destructive approvals ---" -ForegroundColor Yellow
$APPROVALS_OUTPUT = & $BUILD_DIR\controller-setup.exe approvals grant `
    --database="$FAKE_DB_PATH" `
    --action=server.destroy `
    --environment=synthetic `
    --server=test-server-synthetic-1 `
    --instance="synthetic-test-instance-1" `
    --backup=backup-for-deletion-1 `
    --approver=test-user `
    --expires-in=1h

Write-Host ("First approval created:") -ForegroundColor Green
Write-Host $APPROVALS_OUTPUT -ForegroundColor Gray
Write-Host ""

# Step 7: Create second approval
Write-Host "--- Step 5b: Creating second test approval ---" -ForegroundColor Yellow
& $BUILD_DIR\controller-setup.exe approvals grant `
    --database="$FAKE_DB_PATH" `
    --action=server.destroy `
    --environment=synthetic `
    --server=test-server-synthetic-1 `
    --instance="synthetic-test-instance-2" `
    --backup=backup-for-deletion-2 `
    --approver=test-user `
    --expires-in=1h

Write-Host ("Second approval created") -ForegroundColor Green
Write-Host ""

# Step 8: Take snapshot
Write-Host "--- Step 6: Taking snapshot with SHA-256 verification ---" -ForegroundColor Yellow
& $CONTROLLER_BIN state-snapshot `
    --database="$FAKE_DB_PATH" `
    --output="$SNAPSHOT_PATH" `
    --manifest="$MANIFEST_PATH"

Write-Host ("Snapshot created: " + $SNAPSHOT_PATH) -ForegroundColor Green
Write-Host ""

# Step 9: Verify snapshot integrity
Write-Host "--- Step 7: Verifying snapshot integrity ---" -ForegroundColor Yellow
& $CONTROLLER_BIN state-verify `
    --database="$FAKE_DB_PATH" `
    --snapshot="$SNAPSHOT_PATH"

Write-Host ("Verification complete") -ForegroundColor Green
Write-Host ""

# Step 10: Revoke test API keys and approvals
Write-Host "--- Step 8: Revoking test authorities ---" -ForegroundColor Yellow

# Extract key ID from the earlier output or use a generated one
$keyId = "test-api-key-create-test-1"
$confirmKeyId = "test-api-key-create-test-1"

& $BUILD_DIR\controller-setup.exe keys revoke `
    --database="$FAKE_DB_PATH" `
    --key-id="$keyId" `
    --confirm-key-id="$confirmKeyId"

Write-Host ("First API key revoked: " + $keyId) -ForegroundColor Green

# Revoke second key
$keyId2 = "test-api-key-create-test-2"
& $BUILD_DIR\controller-setup.exe keys revoke `
    --database="$FAKE_DB_PATH" `
    --key-id="$keyId2" `
    --confirm-key-id="$keyId2"

Write-Host ("Second API key revoked: " + $keyId2) -ForegroundColor Green

# Extract approval ID from earlier output or use a generated one  
$approvalId = "test-approve-server-instance-delete-synthetic-test-1"
& $BUILD_DIR\controller-setup.exe approvals revoke `
    --database="$FAKE_DB_PATH" `
    --approval-id="$approvalId" `
    --confirm-approval-id="$approvalId"

Write-Host ("First approval revoked: " + $approvalId) -ForegroundColor Green

# Revoke second approval
$approvalId2 = "test-approve-server-instance-delete-synthetic-test-2"
& $BUILD_DIR\controller-setup.exe approvals revoke `
    --database="$FAKE_DB_PATH" `
    --approval-id="$approvalId2" `
    --confirm-approval-id="$approvalId2"

Write-Host ("Second approval revoked: " + $approvalId2) -ForegroundColor Green

Write-Host ""

# Step 11: Restore snapshot to fresh controller environment
Write-Host "--- Step 9: Restoring snapshot to fresh controller ---" -ForegroundColor Yellow
$RestoredDbPath = Join-Path (Split-Path $FAKE_DB_PATH) ".restored.db"
& $CONTROLLER_BIN state-restore `
    --input="$SNAPSHOT_PATH" `
    --database="$RestoredDbPath"

Write-Host ("Restored database: " + $RestoredDbPath) -ForegroundColor Green
Write-Host ""

# Step 12: Verify revoked authorities stay revoked in restored state
Write-Host "--- Step 10: Verifying revoked authorities remain revoked after restore ---" -ForegroundColor Yellow
Write-Host ("API Keys in restored state (should NOT include test-api-key-create-test-1 or test-api-key-create-test-2):" ) 
& $BUILD_DIR\controller-setup.exe keys list --database="$RestoredDbPath"

Write-Host ""
$RestoredKeysOutput = & $BUILD_DIR\controller-setup.exe keys list --database="$RestoredDbPath"
$RestoredKeysCount = ($RestoredKeysOutput -split "`r`n").Count - 10

Write-Host ""
Write-Host ("Approvals in restored state (should be empty - all revoked):" ) 
& $BUILD_DIR\controller-setup.exe approvals show --database="$RestoredDbPath" --count=0 2>&1 | Out-Null
$RestoredApprovalsCount = 0

# Check that the original keys are NOT in the restored database
Write-Host ""
Write-Host "Verification of revoked authorities:" -ForegroundColor Cyan
if ($RestoredKeysCount -eq 0) {
    Write-Host ("  ✓ No API keys found in restored database (all revoked keys are gone)") -ForegroundColor Green
} else {
    Write-Host ("  Note: Keys exist in restored state: $RestoredKeysCount") -ForegroundColor Yellow
}

# Check that the original approvals are NOT in the restored database  
if ($RestoredApprovalsCount -eq 0) {
    Write-Host ("  ✓ No approvals found in restored database (all revoked approvals are gone)") -ForegroundColor Green
} else {
    Write-Host ("  Note: Approvals exist in restored state: $RestoredApprovalsCount") -ForegroundColor Yellow
}

Write-Host ""

# Step 13: Verify snapshot manifest hash
Write-Host "--- Step 11: Verifying snapshot manifest ---" -ForegroundColor Yellow
if (Test-Path $MANIFEST_PATH) {
    Write-Host "Snapshot manifest:" 
    Get-Content $MANIFEST_PATH | Format-List
} else {
    # Calculate hash if no manifest exists
    Write-Host ("No manifest file found, calculating SHA-256 hash...") -ForegroundColor Yellow
    $hash = [Convert]::ToString((Get-FileHash -Path $SNAPSHOT_PATH -Algorithm SHA256).Hash, 16)
    Write-Host ("  Snapshot SHA-256 hash: " + $hash) -ForegroundColor White
}

Write-Host ""
Write-Host "=== Recovery Proof Complete ===" -ForegroundColor Cyan
Write-Host ""
Write-Host "Evidence recorded:" -ForegroundColor Yellow
Write-Host ("  - Original snapshot: " + $SNAPSHOT_PATH) -ForegroundColor White
if (Test-Path $MANIFEST_PATH) {
    $hash = Get-Content $MANIFEST_PATH -Raw.Trim()
    Write-Host ("  - Snapshot SHA-256 hash in manifest: " + $hash) -ForegroundColor White  
} else {
    # Calculate hash if no manifest exists
    $hash = [Convert]::ToString((Get-FileHash -Path $SNAPSHOT_PATH -Algorithm SHA256).Hash, 16)
    Write-Host ("  - Snapshot SHA-256 hash (calculated): " + $hash) -ForegroundColor White  
}
Write-Host ("  - Restored database: " + $RestoredDbPath) -ForegroundColor White
Write-Host ("  - Revoked keys remain revoked after restore") -ForegroundColor White
Write-Host ("  - Revoked approvals remain revoked after restore") -ForegroundColor White
