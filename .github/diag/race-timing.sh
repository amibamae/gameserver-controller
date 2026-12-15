#!/usr/bin/env bash
# TEMPORARY diagnostic for PR #683: measure where internal/controllerruntime
# spends time under -race. Removed before the PR leaves draft.
set -uo pipefail
stamp() { perl -MTime::HiRes=time -ne 'BEGIN{$|=1} printf "%.3f %s", time, $_'; }
six='^(TestManagementWakesADestroyedServerFromItsBackup|TestManagementKeepsTheShippedDefaultRefusal|TestManagementNeverStartsAWakeFromBadEvidence|TestManagementReconcilesALostWakeCreate|TestReferenceControllerRefusesAWakeFromTheWrongBackup|TestReferenceControllerRecoversALostWakeCreateWithoutASecondVM)$'
echo "::group::six wake tests, -race -v, timestamped"
go test -race -count=1 -v ./internal/controllerruntime -run "$six" 2>&1 | stamp | tee six-race.log
echo "::endgroup::"
start=$(date +%s)
go test -race -count=1 -timeout 30m -v ./internal/controllerruntime 2>&1 | stamp > pkg-race.log
echo "full controllerruntime -race wall: $(( $(date +%s) - start ))s; result: $(grep -E ' (ok|FAIL)\s+github' pkg-race.log)"
go test -count=1 -v ./internal/controllerruntime > pkg-plain.log 2>&1
summary() { grep -E '^[0-9.]+ --- (PASS|FAIL|SKIP): Test[^/ ]+ \(' "$1" | sed -E 's/^[0-9.]+ --- ([A-Z]+): (Test[^ ]+) \(([0-9.]+)s\)/\3 \1 \2/' | sort -rn; }
grep -E '^--- (PASS|FAIL|SKIP): Test[^/ ]+ \(' pkg-plain.log | sed -E 's/^--- ([A-Z]+): (Test[^ ]+) \(([0-9.]+)s\)/\2 \3/' | sort > plain.txt
summary pkg-race.log | awk '{print $3, $1, $2}' | sort > race.txt
echo "::group::top-level tests by race seconds (race plain status name)"
join race.txt plain.txt | awk '{printf "%8.2f %7.2f %s %s\n", $2, $4, $3, $1}' | sort -rn | head -80
echo "::endgroup::"
join race.txt plain.txt | awk '{r+=$2; p+=$4; n++} $2>=5{b++; br+=$2} END{printf "tests %d, race sum %.0fs, plain sum %.0fs, %d tests >=5s summing %.0fs\n", n, r, p, b, br}'
echo "::group::tail of each test: seconds from its last log line to its --- line"
awk '/^[0-9.]+ === RUN   Test[^\/]+$/{name=$4; last=$1; next} /^[0-9.]+ --- (PASS|FAIL|SKIP): Test[^\/ ]+ /{if($4==name) printf "%7.2f %s\n", $1-last, name; next} {last=$1}' pkg-race.log | sort -rn | head -40
echo "::endgroup::"
