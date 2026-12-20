#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
SBANK_BIN=${SBANK_BIN:-$REPO_ROOT/bin/sbank}
TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/slurm-bank-acct-mgmt.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT

if [ ! -x "$SBANK_BIN" ]; then
    echo "ERROR: sbank binary not found or not executable at $SBANK_BIN (run 'make build' first)" >&2
    exit 1
fi

FAKE_BIN="$TMP_ROOT/bin"
STATE_DIR="$TMP_ROOT/state"
LOG="$TMP_ROOT/slurm.log"
AUDIT_LOG="$TMP_ROOT/audit.jsonl"
mkdir -p "$FAKE_BIN" "$STATE_DIR"

export PATH="$FAKE_BIN:$PATH"
export SBANK_TEST_STATE="$STATE_DIR"
export SBANK_TEST_LOG="$LOG"
export SLURMBANK_LOCK_DIR="$TMP_ROOT/locks"
export SLURMBANK_AUDIT_LOG="$AUDIT_LOG"

cat > "$FAKE_BIN/sacctmgr" <<'EOF_SACCTMGR'
#!/usr/bin/env bash
set -euo pipefail
printf 'sacctmgr %s\n' "$*" >> "$SBANK_TEST_LOG"
args="$*"

read_state() {
    local f="$SBANK_TEST_STATE/$1"
    if [ -f "$f" ]; then
        cat "$f"
    else
        printf '%s' "${2:-}"
    fi
}

case "$args" in
    *"list associations"*"Format=Account,User,Partition,ParentName,ID,GrpCPUMins,GrpTRESMins%1000"*"WOPLimits"*)
        acct=""
        for a in "$@"; do
            case "$a" in
                Accounts=*) acct=${a#Accounts=} ;;
            esac
        done
        if [ -f "$SBANK_TEST_STATE/cpu_${acct}" ]; then
            cpu=$(read_state "cpu_${acct}")
            tres=$(read_state "tres_${acct}")
            parent=$(read_state "parent_${acct}" "root")
            id=$(read_state "id_${acct}" "42")
            printf '%s|||%s|%s|%s|%s\n' "$acct" "$parent" "$id" "$cpu" "$tres"
        fi
        ;;
    *"list cluster"*"Format=Cluster,TRES%1000"*)
        printf 'c1|billing=100,cpu=64,gres/gpu=4,gres/gpu:a100=2,node=8,license/matlab=10\n'
        ;;
    *"modify account"*"GrpCPUMins="*|*"modify account"*"GrpTRESMins="*)
        acct=""
        for a in "$@"; do
            case "$a" in
                account=*) acct=${a#account=} ;;
            esac
        done
        if [ "$(read_state "fail_modify_${acct}" "0")" = "1" ]; then
            exit 1
        fi
        if [ "$(read_state "corrupt_readback_${acct}" "0")" = "1" ]; then
            # Simulate write succeeding in slurmdbd but read-back mismatching
            printf '999999' > "$SBANK_TEST_STATE/cpu_${acct}"
            exit 0
        fi
        for a in "$@"; do
            case "$a" in
                GrpCPUMins=*)
                    printf '%s' "${a#GrpCPUMins=}" > "$SBANK_TEST_STATE/cpu_${acct}"
                    ;;
                GrpTRESMins=*)
                    spec=${a#GrpTRESMins=}
                    cur=$(read_state "tres_${acct}")
                    IFS=',' read -r -a pairs <<< "$spec"
                    for pair in "${pairs[@]}"; do
                        k=${pair%%=*}
                        v=${pair#*=}
                        new_cur=""
                        replaced=0
                        IFS=',' read -r -a existing <<< "$cur"
                        for e in "${existing[@]}"; do
                            [ -z "$e" ] && continue
                            ek=${e%%=*}
                            if [ "$ek" = "$k" ]; then
                                new_cur="${new_cur:+${new_cur},}${k}=${v}"
                                replaced=1
                            else
                                new_cur="${new_cur:+${new_cur},}${e}"
                            fi
                        done
                        if [ "$replaced" = "0" ]; then
                            new_cur="${new_cur:+${new_cur},}${k}=${v}"
                        fi
                        cur="$new_cur"
                    done
                    printf '%s' "$cur" > "$SBANK_TEST_STATE/tres_${acct}"
                    ;;
            esac
        done
        ;;
    *"list associations"*"format=cluster,account"*)
        printf 'very-long-cluster-name-over-thirty-chars|very-long-account-name-over-thirty-chars\n'
        printf 'very-long-cluster-name-over-thirty-chars|very-long-account-name-over-thirty-chars\n'
        ;;
    *"list accounts withcoordinator"*)
        printf 'subproj|pi1,pi2\n'
        ;;
    *"list association"*"format=Account,User,GrpCPUMins"*)
        printf 'acct-a||%s|\n' "$(read_state "cpu_acct-a" "6000")"
        printf 'acct-b||%s|\n' "$(read_state "cpu_acct-b" "1200")"
        ;;
    *"list accounts withassoc"*)
        printf 'acct-a|alice|\n'
        printf 'acct-b|bob|\n'
        ;;
    *"list users"*"format=User,DefaultAccount,AdminLevel"*)
        printf 'alice||None\n'
        printf 'bob|very-long-default-account-name-over-15|Operator\n'
        ;;
    *"list users"*"format=DefaultAccount%30"*)
        printf 'acct-a\n'
        ;;
esac
EOF_SACCTMGR
chmod +x "$FAKE_BIN/sacctmgr"

cat > "$FAKE_BIN/scontrol" <<'EOF_SCONTROL'
#!/usr/bin/env bash
set -euo pipefail
printf 'scontrol %s\n' "$*" >> "$SBANK_TEST_LOG"
case "$*" in
    *"show config"*)
        printf 'ClusterName = c1\n'
        printf 'PriorityType = priority/multifactor\n'
        printf 'AccountingStorageTRES = billing,cpu,gres/gpu,gres/gpu:a100,node,license/matlab\n'
        printf 'AccountingStorageEnforce = safe\n'
        ;;
    *"show partition"*)
        printf 'PartitionName=gpu Default=YES TRESBillingWeights=CPU=1.0,GRES/gpu=4.0\n'
        printf 'PartitionName=cpu Default=NO TRESBillingWeights=CPU=1.0\n'
        ;;
esac
EOF_SCONTROL
chmod +x "$FAKE_BIN/scontrol"

cat > "$FAKE_BIN/sshare" <<'EOF_SSHARE'
#!/usr/bin/env bash
set -euo pipefail
printf 'sshare %s\n' "$*" >> "$SBANK_TEST_LOG"
args="$*"
if [[ "$args" == *"ID,User,GrpTRESMins,GrpTRESRaw,TRESRunMins"* ]]; then
    acct=""
    prev=""
    for a in "$@"; do
        if [ "$prev" = "-A" ]; then acct="$a"; fi
        prev="$a"
    done
    id=$(cat "$SBANK_TEST_STATE/id_${acct}" 2>/dev/null || echo 42)
    tres=$(cat "$SBANK_TEST_STATE/tres_${acct}" 2>/dev/null || true)
    printf 'CLUSTER: c1\n'
    printf '%s||%s|gres/gpu=60,gres/gpu:a100=60,billing=60,node=0,license/matlab=0|gres/gpu=0,gres/gpu:a100=0,billing=0,node=0,license/matlab=0\n' "$id" "$tres"
    exit 0
fi
if [[ "$args" == *"RawUsage,TRESRunMins"* ]]; then
    printf 'CLUSTER: c1\n'
    printf 'acct-a||36000|cpu=1200\n'
    printf 'acct-a|alice|36000|cpu=1200\n'
    exit 0
fi
printf 'acct-a||x|x|36000|\n'
printf 'acct-a|alice|x|x|36000|\n'
EOF_SSHARE
chmod +x "$FAKE_BIN/sshare"

cat > "$FAKE_BIN/sreport" <<'EOF_SREPORT'
#!/usr/bin/env bash
set -euo pipefail
printf 'sreport %s\n' "$*" >> "$SBANK_TEST_LOG"
printf 'c1|acct-a||x|600|\n'
printf 'c1|acct-a|alice|x|600|\n'
EOF_SREPORT
chmod +x "$FAKE_BIN/sreport"

cat > "$FAKE_BIN/sinfo" <<'EOF_SINFO'
#!/usr/bin/env bash
set -euo pipefail
printf 'sinfo %s\n' "$*" >> "$SBANK_TEST_LOG"
printf '32 gpu\n'
EOF_SINFO
chmod +x "$FAKE_BIN/sinfo"

PASS=0
FAIL=0

assert_ok() {
    local desc=$1; shift
    if OUT=$("$@" 2>&1); then
        PASS=$((PASS + 1))
        printf 'ok - %s\n' "$desc"
    else
        FAIL=$((FAIL + 1))
        printf 'NOT OK - %s\n  output: %s\n' "$desc" "$OUT"
    fi
}

assert_fail() {
    local desc=$1
    local pat=$2
    shift 2
    if OUT=$("$@" 2>&1); then
        FAIL=$((FAIL + 1))
        printf 'NOT OK - %s (unexpectedly succeeded: %s)\n' "$desc" "$OUT"
    elif [[ "$OUT" == *"$pat"* ]]; then
        PASS=$((PASS + 1))
        printf 'ok - %s\n' "$desc"
    else
        FAIL=$((FAIL + 1))
        printf 'NOT OK - %s\n  expected pattern: %s\n  got: %s\n' "$desc" "$pat" "$OUT"
    fi
}

assert_contains() {
    local desc=$1
    local hay=$2
    local needle=$3
    if [[ "$hay" == *"$needle"* ]]; then
        PASS=$((PASS + 1))
        printf 'ok - %s\n' "$desc"
    else
        FAIL=$((FAIL + 1))
        printf 'NOT OK - %s\n  expected %q in:\n%s\n' "$desc" "$needle" "$hay"
    fi
}

# Seed initial account state
printf '6000' > "$STATE_DIR/cpu_acct-a"
printf '1200' > "$STATE_DIR/cpu_acct-b"
printf '42' > "$STATE_DIR/id_acct-a"
printf '43' > "$STATE_DIR/id_acct-b"
printf 'gres/gpu=600,billing=1200' > "$STATE_DIR/tres_acct-a"
printf '' > "$STATE_DIR/tres_acct-b"

# 1. Project hierarchy, metadata, modify, delete --parent, suspend/resume, coordinators
assert_ok "project create with hierarchy and policy metadata" \
    "$SBANK_BIN" project create -c c1 -a subproj --parent dept-a --org physics --desc "High Energy" --qos normal,high --defaultqos normal --fairshare 50
assert_contains "project create forwards parent/org/desc/qos/fairshare" "$(cat "$LOG")" "parent=dept-a GrpCPUMins=0 Organization=physics Description=High Energy QOS=normal,high DefaultQOS=normal Fairshare=50"

assert_ok "project modify updates concurrency and policy limits" \
    "$SBANK_BIN" project modify -c c1 -a subproj --parent dept-b --maxjobs 50 --maxsubmit 100 --grptres cpu=64,gres/gpu=4
assert_contains "project modify forwards MaxJobs/MaxSubmitJobs/GrpTRES" "$(cat "$LOG")" "MaxJobs=50 MaxSubmitJobs=100 GrpTRES=cpu=64,gres/gpu=4"

assert_ok "project delete supports --parent for sub-accounts" \
    "$SBANK_BIN" project delete -c c1 -a subproj --parent dept-b
assert_contains "project delete forwards custom parent" "$(cat "$LOG")" "delete account subproj cluster=c1 parent=dept-b"

assert_ok "project suspend sets MaxSubmitJobs=0 and logs audit" \
    "$SBANK_BIN" project suspend -c c1 -a acct-a --reason "audit hold"
assert_contains "project suspend sets MaxSubmitJobs=0" "$(cat "$LOG")" "MaxSubmitJobs=0"
assert_contains "project suspend writes audit entry" "$(cat "$AUDIT_LOG")" '"op":"suspend"'

assert_ok "project resume sets MaxSubmitJobs=-1 and logs audit" \
    "$SBANK_BIN" project resume -c c1 -a acct-a --reason "cleared"
assert_contains "project resume sets MaxSubmitJobs=-1" "$(cat "$LOG")" "MaxSubmitJobs=-1"
assert_contains "project resume writes audit entry" "$(cat "$AUDIT_LOG")" '"op":"resume"'

assert_ok "project coordinator add" "$SBANK_BIN" project coordinator add -a subproj -u pi1
assert_ok "project coordinator del" "$SBANK_BIN" project coordinator del -a subproj -u pi2
assert_ok "project coordinator list json" "$SBANK_BIN" project coordinator list -a subproj -F json
assert_contains "coordinator list json includes pi1" "$OUT" '"pi1"'

assert_ok "project useradd with partition/qos/fairshare/maxtresmins" \
    "$SBANK_BIN" project useradd -c c1 -a acct-a -u alice -s --partition gpu --qos high --fairshare 20 --maxtresmins cpu=6000
assert_contains "project useradd forwards policy args" "$(cat "$LOG")" "partition=gpu QOS=high Fairshare=20 MaxTRESMins=cpu=6000"

assert_ok "project list json preserves >30-char identifiers" \
    "$SBANK_BIN" project list -c c1 -F json
assert_contains "project list json no truncation" "$OUT" "very-long-account-name-over-thirty-chars"

# 2. User CRUD and pipe-delimited JSON list
assert_ok "user create with policy flags" \
    "$SBANK_BIN" user create -c c1 -a acct-a -u charlie --defaultaccount acct-a --adminlevel Operator --qos normal --fairshare 10
assert_ok "user modify sets MaxTRESMins and DefaultAccount" \
    "$SBANK_BIN" user modify -c c1 -a acct-a -u charlie --defaultaccount acct-b --maxjobs 10 --maxtresmins gres/gpu=600
assert_ok "user delete removes user" \
    "$SBANK_BIN" user delete -c c1 -a acct-a -u charlie
assert_ok "user list json handles empty DefaultAccount" \
    "$SBANK_BIN" user list -c c1 -F json
assert_contains "user list json keeps AdminLevel aligned" "$OUT" '"admin_level": "None"'

# 3. Atomic transfer, rollback, post-commit safety, and audit query
assert_fail "transfer rejects same source and destination" "must be different" \
    "$SBANK_BIN" transfer -c c1 --from acct-a --to ACCT-A -t 5

assert_ok "transfer moves 20 CPU-hours from acct-a to acct-b" \
    "$SBANK_BIN" transfer -c c1 --from acct-a --to acct-b -t 20 --reason "Q2 rebalance"
assert_contains "acct-a debited to 4800" "$(cat "$STATE_DIR/cpu_acct-a")" "4800"
assert_contains "acct-b credited to 2400" "$(cat "$STATE_DIR/cpu_acct-b")" "2400"

# Simulate destination write failure -> must roll back source
printf '1' > "$STATE_DIR/fail_modify_acct-b"
assert_fail "transfer rolls back source on destination write failure" "rolled back" \
    "$SBANK_BIN" transfer -c c1 --from acct-a --to acct-b -t 10 --reason "will fail"
printf '0' > "$STATE_DIR/fail_modify_acct-b"
assert_contains "acct-a restored to 4800 after rollback" "$(cat "$STATE_DIR/cpu_acct-a")" "4800"

# Simulate post-write verification failure -> must NOT roll back (no hour duplication)
printf '1' > "$STATE_DIR/corrupt_readback_acct-b"
assert_fail "transfer does not roll back after Slurm credit committed" "not rolling back" \
    "$SBANK_BIN" transfer -c c1 --from acct-a --to acct-b -t 5 --reason "post-write check"
printf '0' > "$STATE_DIR/corrupt_readback_acct-b"
assert_contains "acct-a stayed at 4500 (not duplicated)" "$(cat "$STATE_DIR/cpu_acct-a")" "4500"

# 4. Generalized TRES (typed GPU, node, license/*) and mem rejection
assert_ok "deposit supports typed GPU gres/gpu:a100" \
    "$SBANK_BIN" deposit -c c1 -a acct-a -t 5 -r gres/gpu:a100 --reason "a100 grant"
assert_ok "deposit supports license/matlab" \
    "$SBANK_BIN" deposit -c c1 -a acct-a -t 10 -r license/matlab
assert_fail "deposit still rejects mem TRES" "unsupported TRES 'mem'" \
    "$SBANK_BIN" deposit -c c1 -a acct-a -t 1 -r mem

# 5. Project expire -r all writes per-TRES audit records
assert_ok "project expire -r all succeeds with read-back verification" \
    "$SBANK_BIN" project expire -c c1 -a acct-a -r all --reason "grant ended"
assert_contains "acct-a CPU zeroed" "$(cat "$STATE_DIR/cpu_acct-a")" "0"

# 6. Audit CLI query in text, json, csv
assert_ok "audit list json filters by op=expire" \
    "$SBANK_BIN" audit list -c c1 -a acct-a --op expire -F json
assert_contains "audit expire includes cpu" "$OUT" '"tres": "cpu"'
assert_contains "audit expire includes gres/gpu" "$OUT" '"tres": "gres/gpu"'
assert_contains "audit expire includes billing" "$OUT" '"tres": "billing"'
assert_contains "audit expire includes gres/gpu:a100" "$OUT" '"tres": "gres/gpu:a100"'

assert_ok "audit list csv with limit" \
    "$SBANK_BIN" audit list -n 3 -F csv
assert_contains "audit csv has header" "$OUT" "ts,op,actor,host,cluster,account,tres"

# 7. Balance --committed, -e/--enddate, -b -F csv, cluster weights, multi-node GPU & billing scripts
printf '6000' > "$STATE_DIR/cpu_acct-a"
assert_ok "balance statement --committed json" \
    "$SBANK_BIN" balance statement -c c1 -a acct-a -u alice --committed -F json
assert_contains "committed json includes running: 20" "$OUT" '"running": 20'
assert_contains "committed json includes effective_available: 70" "$OUT" '"effective_available": 70'

assert_ok "balance statement -s -e passes explicit end date" \
    "$SBANK_BIN" balance statement -c c1 -a acct-a -u alice -s 2026-01-01 -e 2026-03-31
assert_contains "sreport received end=2026-03-31" "$(cat "$LOG")" "end=2026-03-31"

assert_fail "balance statement rejects -e without -s" "requires a start date" \
    "$SBANK_BIN" balance statement -c c1 -a acct-a -e 2026-03-31

assert_ok "balance statement -b -F csv works" \
    "$SBANK_BIN" balance statement -c c1 -b acct-a -F csv
assert_contains "balance -b csv has header" "$OUT" "cluster,account,tres,available"

assert_ok "cluster weights json" \
    "$SBANK_BIN" cluster weights -c c1 -F json
assert_contains "cluster weights includes TRESBillingWeights" "$OUT" "CPU=1.0,GRES/gpu=4.0"

JOB_MULTI="$TMP_ROOT/multi-gpu.sh"
cat > "$JOB_MULTI" <<'EOF_JOB'
#!/bin/bash
#SBATCH -N 4
#SBATCH -t 03:00:00
#SBATCH --gres=gpu:a100:2
#SBATCH -p gpu
EOF_JOB
assert_ok "time estimatescript multiplies per-node --gres=gpu by nodes" \
    "$SBANK_BIN" time estimatescript -s "$JOB_MULTI" -c c1 -r gres/gpu:a100
assert_contains "multi-node GPU estimate is 24" "$OUT" "24"

JOB_BILL="$TMP_ROOT/billing.sh"
cat > "$JOB_BILL" <<'EOF_JOB2'
#!/bin/bash
#SBATCH -n 4
#SBATCH -c 2
#SBATCH -t 02:00:00
#SBATCH --gpus=2
#SBATCH -p gpu
EOF_JOB2
assert_ok "time estimatescript estimates billing hours using TRESBillingWeights" \
    "$SBANK_BIN" time estimatescript -s "$JOB_BILL" -c c1 -r billing
assert_contains "billing estimate is 32" "$OUT" "32"

assert_fail "time estimatescript rejects unsupported TRES" "unsupported TRES" \
    "$SBANK_BIN" time estimatescript -s "$JOB_BILL" -c c1 -r bogus

# 8. Leading-dash / injection rejection across admin commands
assert_fail "project create rejects leading-dash account" "must not start with '-'" \
    "$SBANK_BIN" project create -c c1 -a -evil
assert_fail "cluster create rejects leading-dash cluster" "must not start with '-'" \
    "$SBANK_BIN" cluster create -c -evil
assert_fail "user delete rejects leading-dash user" "must not start with '-'" \
    "$SBANK_BIN" user delete -c c1 -u -evil
assert_fail "cluster cpupernode rejects leading-dash cluster" "must not start with '-'" \
    "$SBANK_BIN" cluster cpupernode -c -evil

printf 'passed=%d failed=%d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
