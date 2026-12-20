#!/usr/bin/env bash
set -euo pipefail
cluster=sbankci
account=ci-bank
export SLURMBANK_LOCK_DIR=${SLURMBANK_LOCK_DIR:?}
# Propagation checks are bounded; mutations themselves are never retried.
wait_for() {
    local attempt status
    for attempt in {1..90}; do
        if "$@"; then
            return 0
        else
            status=$?
            [[ $status -ne 2 ]] || return 2
        fi
        sleep 1
    done
    printf 'Timed out waiting for: %s\n' "$*" >&2
    return 1
}
account_cpu() {
    sacctmgr -nP list associations where cluster="$cluster" account="$account" format=User,GrpCPUMins WOPLimits |
        awk -F'|' '$1 == "" { print $2 }'
}
gpu_synced() {
    local record
    record=$(sshare -M "$cluster" -A "$account" -a -nP -o User,GrpTRESMins)
    printf '%s\n' "$record" | grep -Eq "^\|.*gres/gpu=$1(,|$)"
}
job_completed() {
    local state
    state=$(sacct -nP -j "$1" -o JobIDRaw,State | awk -F'|' -v id="$1" '$1 == id {print $2}')
    case "$state" in
        FAILED*|CANCELLED*|TIMEOUT*|NODE_FAIL*) echo "Job $1 ended in $state" >&2; return 2 ;;
    esac
    [[ $state == COMPLETED ]]
}
submit() {
    runuser -u sbankci -- sbatch --parsable -A "$account" --gres=gpu:1 \
        --cpus-per-task=1 --time="$1" --output=/tmp/sbank-ci-%j.log --wrap='sleep 5'
}

sbank project create -c "$cluster" -a "$account"
test "$(account_cpu)" = 0
sbank deposit -c "$cluster" -a "$account" -t 2
test "$(account_cpu)" = 120
sbank deduct -c "$cluster" -a "$account" -t 1
test "$(account_cpu)" = 60
sacctmgr -i add user sbankci cluster="$cluster" account="$account"
# Raise the CPU allocation so only GPU minutes constrain the jobs below.
sacctmgr -i modify account where cluster="$cluster" account="$account" set GrpCPUMins=12000 GrpTRESMins=gres/gpu=0
wait_for gpu_synced 0
sbank deposit -c "$cluster" -a "$account" -t 2 -r gres/gpu
wait_for gpu_synced 120
sbank deduct -c "$cluster" -a "$account" -t 1 -r gres/gpu
wait_for gpu_synced 60
first=$(submit 00:01:00)
first=${first%%;*}
wait_for job_completed "$first"
echo 'PASS: a job within the GPU-minute budget completes'

blocked=$(submit 02:00:00)
blocked=${blocked%%;*}
blocked_for_gpu_minutes() {
    local row
    row=$(squeue -h -j "$blocked" -o '%T|%r')
    [[ $row == PENDING\|AssocGrpGRESMinutes* || $row == PENDING\|AssocGrpGRESRunMinutes* ]]
}
wait_for blocked_for_gpu_minutes
echo 'PASS: Slurm holds a job that exceeds the GPU-minute budget'
sbank deposit -c "$cluster" -a "$account" -t 2 -r gres/gpu
wait_for gpu_synced 180
wait_for job_completed "$blocked"
echo 'PASS: adding credit releases the same held job'

# Acquire the very same advisory lock used by production, then invoke a second
# real CLI process against the running database. It must refuse to mutate.
before=$(account_cpu)
(
    lock_id=$(printf '%s' "${cluster}|${account}" | LC_ALL=C tr '[:upper:]' '[:lower:]')
    lock_key=$(printf '%s' "${lock_id}" | LC_ALL=C tr -c 'a-z0-9_.-' '_' | cut -c1-120)
    lock_sum=$(printf '%s' "${lock_id}" | cksum | awk '{print $1}')
    mkdir -p "$SLURMBANK_LOCK_DIR"
    exec 9>"${SLURMBANK_LOCK_DIR}/sbank.${lock_key}.${lock_sum}.lock"
    flock -n 9
    if sbank deposit -c "$cluster" -a "$account" -t 1 > /tmp/contended.out 2>&1; then
        echo 'Concurrent deposit unexpectedly succeeded' >&2
        exit 1
    fi
    grep -q 'another sbank deposit/deduct operation' /tmp/contended.out
)
test "$(account_cpu)" = "$before"
echo 'PASS: concurrent mutation is rejected without changing the limit'

# Verify RFC-001 features against live Slurm: JSON output, audit log + refund dedup, expire -r all
export SLURMBANK_AUDIT_LOG=/tmp/sbank-ci-audit.jsonl
rm -f "$SLURMBANK_AUDIT_LOG"
sbank balance statement -c "$cluster" -a "$account" -r gres/gpu --format json | grep -q '"tres": "gres/gpu"'
echo 'PASS: sbank balance statement -r gres/gpu --format json succeeds'
sbank refund job -c "$cluster" -a "$account" -j "$first" -r gres/gpu --reason "ci-refund"
grep -q '"op":"refund"' "$SLURMBANK_AUDIT_LOG"
if sbank refund job -c "$cluster" -a "$account" -j "$first" -r gres/gpu > /tmp/dup-refund.out 2>&1; then
    echo 'Duplicate refund unexpectedly succeeded' >&2
    exit 1
fi
grep -q 'already refunded' /tmp/dup-refund.out
echo 'PASS: audit log records refund and rejects duplicate refund'
sbank project expire -c "$cluster" -a "$account" -r all --reason "ci-expire"
test "$(account_cpu)" = 0
wait_for gpu_synced 0
echo 'PASS: project expire -r all zeroes CPU and GPU limits'

# Verify Gold/MAM/SGE account management features against live Slurm
subacct=ci-sub
sbank project create -c "$cluster" -a "$subacct" --parent "$account" --org ci-org --desc "CI Subaccount" --fairshare 10
sbank project modify -c "$cluster" -a "$subacct" --maxjobs 10 --fairshare 20
sbank deposit -c "$cluster" -a "$account" -t 5 --reason "ci-seed"
sbank transfer -c "$cluster" --from "$account" --to "$subacct" -t 2 --reason "ci-transfer"
test "$(account_cpu)" = 180
echo 'PASS: sub-account creation, modify, and atomic transfer succeed'

sbank project coordinator add -a "$subacct" -u sbankci
sbank project coordinator list -a "$subacct" -F json | grep -q '"sbankci"'
sbank project coordinator del -a "$subacct" -u sbankci
echo 'PASS: coordinator add/list/del succeed'

sbank project suspend -c "$cluster" -a "$account" --reason "ci-suspend"
sbank project resume -c "$cluster" -a "$account" --reason "ci-resume"
echo 'PASS: project suspend and resume succeed'

sbank balance statement -c "$cluster" -a "$account" --committed -F json | grep -q '"running"'
sbank cluster weights -c "$cluster" -F json | grep -q '"partition"'
sbank audit list -c "$cluster" -a "$account" --op transfer_out -F json | grep -q '"op": "transfer_out"'
echo 'PASS: balance --committed, cluster weights, and audit list succeed'

sbank user modify -c "$cluster" -a "$account" -u sbankci --maxjobs 5
sbank project delete -c "$cluster" -a "$subacct" --parent "$account"
sbank project delete -c "$cluster" -a "$account"
test -z "$(account_cpu)"
echo 'PASS: test accounts are removed'
