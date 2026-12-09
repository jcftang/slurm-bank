#!/usr/bin/env bash
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "${HERE}/.." && pwd)
SOURCE_DIR=${SBANK_TEST_SOURCE:-$ROOT/src}
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin" "$TMP/locks" "$TMP/state"

cat > "$TMP/bin/sacctmgr" <<'EOS'
#!/usr/bin/env bash
set -u
S=${MOCK_STATE:?}
args="$*"
if [[ "$args" == *"list associations"* ]]; then
  [[ "$args" == *"WOPLimits"* ]] || exit 3
  acct=$(cat "$S/account")
  parent=$(cat "$S/parent")
  cpu=$(cat "$S/cpu")
  gpu=$(cat "$S/gpu")
  if [ "$cpu" = unset ]; then cfield=""; else cfield="$cpu"; fi
  if [ "$gpu" = unset ]; then gfield=""; else gfield="gres/gpu=$gpu"; fi
  if [ -f "$S/assoc_extra_user" ]; then echo "$acct|user1||$parent|101|$cfield|$gfield"; fi
  if [ -f "$S/assoc_extra_partition" ]; then echo "$acct||gpu-part|$parent|102|9999|gres/gpu=9999"; fi
  echo "$acct|||$parent|42|$cfield|$gfield"
  if [ -f "$S/mutate_cpu_after_first" ]; then
    count=0; [ -f "$S/assoc_count" ] && count=$(cat "$S/assoc_count")
    count=$((count + 1)); echo "$count" > "$S/assoc_count"
    if [ "$count" -eq 1 ]; then cat "$S/mutate_cpu_after_first" > "$S/cpu"; fi
  fi
  exit 0
fi
if [[ "$args" == *"list cluster"* ]]; then
  if [ "$(cat "$S/tracked")" = yes ]; then
    echo "$(cat "$S/cluster")|billing=1,cpu=64,gres/gpu=4"
  else
    echo "$(cat "$S/cluster")|billing=1,cpu=64"
  fi
  exit 0
fi
if [[ "$args" == *"modify account"* ]]; then
  printf '%s\n' "$*" > "$S/last_modify"
  if [ -f "$S/sleep_modify" ]; then sleep 2; fi
  if [ -f "$S/fail_modify" ]; then exit 1; fi
  if [ -f "$S/ignore_modify" ]; then exit 0; fi
  for a in "$@"; do
    case "$a" in
      GrpTRESMins=gres/gpu=*)
        if [ -f "$S/modify_writes_unset" ]; then echo unset > "$S/gpu"; else echo "${a##*=}" > "$S/gpu"; fi
        ;;
      GrpCPUMins=*)
        if [ -f "$S/modify_writes_unset" ]; then echo unset > "$S/cpu"; else echo "${a##*=}" > "$S/cpu"; fi
        ;;
    esac
  done
  exit 0
fi
exit 2
EOS
chmod +x "$TMP/bin/sacctmgr"

cat > "$TMP/bin/sshare" <<'EOS'
#!/usr/bin/env bash
set -u
S=${MOCK_STATE:?}
if [ -f "$S/fail_sshare" ]; then exit 1; fi
acct=$(cat "$S/account")
gpu=$(cat "$S/gpu")
used=$(cat "$S/used")
run=$(cat "$S/run")
share_gpu="$gpu"
[ -f "$S/share_gpu_override" ] && share_gpu=$(cat "$S/share_gpu_override")
if [ "$share_gpu" = unset ]; then limits=""; else limits="gres/gpu=$share_gpu"; fi
if [ "$used" = 0 ]; then raw=""; else raw="gres/gpu=$used"; fi
if [ "$run" = 0 ]; then running=""; else running="gres/gpu=$run"; fi
echo "CLUSTER: $(cat "$S/cluster")"
if [ -f "$S/sshare_extra_account" ]; then echo "42||$limits|$raw|$running"; fi
if [ -f "$S/sshare_child_account" ]; then echo "43||gres/gpu=9999|gres/gpu=9000|gres/gpu=900"; fi
echo "42||$limits|$raw|$running"
if [ -f "$S/bump_run_after_first" ] || [ -f "$S/mutate_gpu_after_first_sshare" ]; then
  count=0; [ -f "$S/sshare_count" ] && count=$(cat "$S/sshare_count")
  count=$((count + 1)); echo "$count" > "$S/sshare_count"
  if [ "$count" -eq 1 ]; then
    [ -f "$S/bump_run_after_first" ] && cat "$S/bump_run_after_first" > "$S/run"
    [ -f "$S/mutate_gpu_after_first_sshare" ] && cat "$S/mutate_gpu_after_first_sshare" > "$S/gpu"
  fi
fi
exit 0
EOS
chmod +x "$TMP/bin/sshare"

cat > "$TMP/bin/scontrol" <<'EOS'
#!/usr/bin/env bash
set -u
S=${MOCK_STATE:?}
priority=${MOCK_PRIORITY_TYPE:-priority/multifactor}
enforce=${MOCK_ENFORCE:-safe}
tres=${MOCK_ACCOUNTING_TRES:-gres/gpu,billing,cpu,mem,node}
echo "PriorityType             = $priority"
echo "AccountingStorageTRES    = $tres"
echo "AccountingStorageEnforce = $enforce"
EOS
chmod +x "$TMP/bin/scontrol"

init_state() {
  echo gpuacct > "$TMP/state/account"
  echo tcluster > "$TMP/state/cluster"
  echo root > "$TMP/state/parent"
  echo 6000 > "$TMP/state/cpu"
  echo unset > "$TMP/state/gpu"
  echo 0 > "$TMP/state/used"
  echo 0 > "$TMP/state/run"
  echo yes > "$TMP/state/tracked"
  rm -f "$TMP/state"/fail_* "$TMP/state"/*override "$TMP/state"/assoc_extra_user "$TMP/state"/assoc_extra_partition "$TMP/state"/assoc_count "$TMP/state"/mutate_cpu_after_first "$TMP/state"/mutate_gpu_after_first_sshare "$TMP/state"/ignore_modify "$TMP/state"/modify_writes_unset "$TMP/state"/last_modify "$TMP/state"/sleep_modify "$TMP/state"/sshare_extra_account "$TMP/state"/sshare_child_account "$TMP/state"/bump_run_after_first "$TMP/state"/sshare_count
}

run_cmd() {
  local which=$1; shift
  (
    export MOCK_STATE="$TMP/state" PATH="$TMP/bin:$PATH" SLURMBANK_LOCK_DIR="$TMP/locks" SLURMBANK_DIR="$SOURCE_DIR"
    SACCTMGR="$TMP/bin/sacctmgr"
    FLAGS_TRUE=0; FLAGS_FALSE=1; FLAGS_debug=1
    debug(){ :; }
    die(){ echo "ERROR:$*" >&2; exit 1; }
    DEFINE_string(){ local n=$1 d=$2; eval "FLAGS_${n}=\"$d\""; }
    FLAGS(){
      while [ $# -gt 0 ]; do
        case "$1" in
          --account) FLAGS_account=$2; shift 2;; -a) FLAGS_account=$2; shift 2;;
          --cluster) FLAGS_cluster=$2; shift 2;; -c) FLAGS_cluster=$2; shift 2;;
          --time) FLAGS_time=$2; shift 2;; -t) FLAGS_time=$2; shift 2;;
          --tres) FLAGS_tres=$2; shift 2;; -r) FLAGS_tres=$2; shift 2;;
          *) echo "bad arg $1" >&2; return 2;;
        esac
      done
      FLAGS_ARGV=''
    }
    . "$SOURCE_DIR/sbank-$which"
    "cmd_$which" "$@"
  )
}

run_common() {
  local snippet=$1
  (
    export MOCK_STATE="$TMP/state" PATH="$TMP/bin:$PATH" SLURMBANK_LOCK_DIR="$TMP/locks" SLURMBANK_DIR="$SOURCE_DIR"
    debug(){ :; }
    die(){ echo "ERROR:$*" >&2; exit 1; }
    . "$SOURCE_DIR/sbank-bank-common"
    eval "$snippet"
  )
}

pass=0; fail=0
ok(){ echo "ok - $1"; pass=$((pass+1)); }
notok(){ echo "NOT OK - $1"; fail=$((fail+1)); }
expect_ok(){ local name=$1; shift; if "$@" >"$TMP/test.out" 2>"$TMP/test.err"; then ok "$name"; else cat "$TMP/test.err"; notok "$name"; fi; }
expect_fail(){ local name=$1; shift; if "$@" >"$TMP/test.out" 2>"$TMP/test.err"; then notok "$name"; else ok "$name"; fi; }
expect_fail_msg(){
  local name=$1 expected=$2; shift 2
  if "$@" >"$TMP/test.out" 2>"$TMP/test.err"; then
    echo "unexpectedly succeeded (expected error: $expected)"
    notok "$name"
  elif grep -Fq -- "$expected" "$TMP/test.err"; then
    ok "$name"
  else
    echo "error mismatch: expected=[$expected] got=[$(cat "$TMP/test.err")]"
    notok "$name"
  fi
}
assert_file(){ local name=$1 file=$2 expected=$3; local got; got=$(cat "$file"); if [ "$got" = "$expected" ]; then ok "$name"; else echo "got=$got expected=$expected"; notok "$name"; fi; }
assert_file_contains(){ local name=$1 file=$2 needle=$3; if grep -Fq -- "$needle" "$file"; then ok "$name"; else echo "missing [$needle] in [$(cat "$file")]"; notok "$name"; fi; }

init_state
expect_ok "first GPU deposit on unlimited account" run_cmd deposit -c tcluster -a gpuacct -t 10 -r gres/gpu
# 0 used + 0 run + 2 safety + 600 deposit
assert_file "first deposit initializes full credit plus safety" "$TMP/state/gpu" 602

init_state; echo 600 > "$TMP/state/used"; echo 300 > "$TMP/state/run"
expect_ok "first deposit preserves historical usage and running commitments" run_cmd deposit -c tcluster -a gpuacct -t 10 -r gres/gpu
assert_file "first deposit baseline includes committed state" "$TMP/state/gpu" 1502

init_state; echo 6000 > "$TMP/state/gpu"; echo 1200 > "$TMP/state/used"; echo 600 > "$TMP/state/run"
expect_ok "GPU deduct within withdrawable credit" run_cmd deduct -c tcluster -a gpuacct -t 10 -r gres/gpu
assert_file "GPU deduct lowers allocation" "$TMP/state/gpu" 5400

init_state; echo 6000 > "$TMP/state/gpu"; echo 5000 > "$TMP/state/used"; echo 500 > "$TMP/state/run"
expect_fail "GPU deduct refuses to consume usage/running commitment" run_cmd deduct -c tcluster -a gpuacct -t 10 -r gres/gpu
assert_file "failed deduct leaves limit unchanged" "$TMP/state/gpu" 6000

init_state
expect_fail "GPU deduct refuses unlimited account" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo 6000 > "$TMP/state/gpu"; echo 1000 > "$TMP/state/used"; echo 200 > "$TMP/state/run"
expect_fail "leading-zero hours rejected" run_cmd deposit -c tcluster -a gpuacct -t 010 -r gres/gpu
expect_fail "08 rejected instead of octal error" run_cmd deposit -c tcluster -a gpuacct -t 08 -r gres/gpu
expect_fail "huge hours rejected before overflow" run_cmd deposit -c tcluster -a gpuacct -t 9223372036854775807 -r gres/gpu

init_state; echo 9223372036854775800 > "$TMP/state/gpu"; echo 0 > "$TMP/state/used"; echo 0 > "$TMP/state/run"
expect_fail "existing-limit addition overflow rejected" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "overflow rejection leaves limit" "$TMP/state/gpu" 9223372036854775800

init_state; echo 6000 > "$TMP/state/gpu"; echo 5000 > "$TMP/state/share_gpu_override"
expect_fail "DB/slurmctld limit mismatch rejected" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo no > "$TMP/state/tracked"
expect_fail "untracked generic GPU TRES rejected" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo '' > "$TMP/state/parent"
expect_fail "root association GPU banking rejected" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; touch "$TMP/state/assoc_extra_user"; echo 6000 > "$TMP/state/gpu"
expect_ok "user associations do not confuse account selection" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "account-level limit changed" "$TMP/state/gpu" 6060

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/sshare_extra_account"
expect_fail "ambiguous sshare account output fails closed" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/sshare_child_account"
expect_ok "child-account sshare rows are ignored by association ID" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "exact association receives update despite child row" "$TMP/state/gpu" 6060

init_state; echo 6000 > "$TMP/state/gpu"; echo 5000 > "$TMP/state/used"; echo 0 > "$TMP/state/run"; echo 500 > "$TMP/state/bump_run_after_first"
expect_fail "deduct refresh catches newly committed running GPU time" run_cmd deduct -c tcluster -a gpuacct -t 10 -r gres/gpu
assert_file "race-rejected deduct leaves limit" "$TMP/state/gpu" 6000

init_state; echo 600 > "$TMP/state/bump_run_after_first"
expect_ok "initial deposit refresh includes job that starts mid-command" run_cmd deposit -c tcluster -a gpuacct -t 10 -r gres/gpu
assert_file "initial deposit uses refreshed running baseline" "$TMP/state/gpu" 1202

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/fail_modify"
expect_fail "failed sacctmgr modification propagates failure" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "failed modification leaves limit" "$TMP/state/gpu" 6000

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/sleep_modify"
run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu >"$TMP/lock-first.out" 2>"$TMP/lock-first.err" &
lock_pid=$!
sleep 0.2
expect_fail "account flock rejects concurrent sbank mutation" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
wait "$lock_pid" || notok "first locked mutation completes"
rm -f "$TMP/state/sleep_modify"

init_state
expect_ok "CPU deposit still works" run_cmd deposit -c tcluster -a gpuacct -t 5
assert_file "CPU deposit arithmetic" "$TMP/state/cpu" 6300
expect_ok "CPU deduct still works" run_cmd deduct -c tcluster -a gpuacct -t 5
assert_file "CPU deduct arithmetic" "$TMP/state/cpu" 6000

init_state; echo unset > "$TMP/state/cpu"
expect_fail_msg "CPU unlimited limit (empty) not assumed to be zero" "CPU limit is unset" run_cmd deposit -c tcluster -a gpuacct -t 1
init_state; echo -1 > "$TMP/state/cpu"
expect_fail_msg "CPU unlimited limit (-1) not assumed to be zero" "CPU limit is unset" run_cmd deposit -c tcluster -a gpuacct -t 1

init_state; echo 6000 > "$TMP/state/gpu"
export MOCK_PRIORITY_TYPE=priority/basic
expect_fail "GPU banking requires priority/multifactor" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
unset MOCK_PRIORITY_TYPE

init_state; echo 6000 > "$TMP/state/gpu"
export MOCK_ACCOUNTING_TRES=gres/gpu:a100,billing,cpu,mem,node
expect_fail "typed GPU tracking alone does not satisfy generic gres/gpu banking" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
unset MOCK_ACCOUNTING_TRES

init_state; echo 6000 > "$TMP/state/gpu"
export MOCK_ENFORCE=associations
expect_fail "GPU banking requires limits enforcement" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
unset MOCK_ENFORCE

init_state; echo 6000 > "$TMP/state/gpu"
export MOCK_ENFORCE=limits
expect_ok "GPU banking accepts limits enforcement" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
unset MOCK_ENFORCE

init_state; echo 6000 > "$TMP/state/gpu"
export MOCK_ENFORCE=all
expect_ok "GPU banking accepts all enforcement" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
unset MOCK_ENFORCE

# Case-insensitive lock contention and canonical account name in sacctmgr modify
init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/sleep_modify"
run_cmd deposit -c MyCluster -a MyAcct -t 1 -r gres/gpu >"$TMP/lock-ci.out" 2>"$TMP/lock-ci.err" &
lock_pid=$!
sleep 0.2
expect_fail_msg "case-insensitive account flock rejects mixed-case concurrent mutation" "another sbank deposit/deduct operation" run_cmd deposit -c mycluster -a myacct -t 1 -r gres/gpu
wait "$lock_pid" || notok "mixed-case locked mutation completes"
assert_file_contains "GPU deposit passes canonical account name to sacctmgr modify" "$TMP/state/last_modify" "account=gpuacct"

init_state
expect_ok "CPU deposit with mixed-case account flag succeeds" run_cmd deposit -c tcluster -a GpuAcct -t 1
assert_file_contains "CPU deposit passes canonical account name to sacctmgr modify" "$TMP/state/last_modify" "account=gpuacct"
expect_ok "CPU deduct with mixed-case account flag succeeds" run_cmd deduct -c tcluster -a GpuAcct -t 1
assert_file_contains "CPU deduct passes canonical account name to sacctmgr modify" "$TMP/state/last_modify" "account=gpuacct"

init_state; echo 6000 > "$TMP/state/gpu"
expect_ok "GPU deduct with mixed-case account flag succeeds" run_cmd deduct -c tcluster -a GpuAcct -t 1 -r gres/gpu
assert_file_contains "GPU deduct passes canonical account name to sacctmgr modify" "$TMP/state/last_modify" "account=gpuacct"

# Identifier validation: empty, comma-separated, and whitespace cluster/account names
init_state
expect_fail_msg "deposit rejects empty cluster" "cluster must not be empty" run_cmd deposit -c "" -a gpuacct -t 1
expect_fail_msg "deposit rejects empty account" "account must not be empty" run_cmd deposit -c tcluster -a "" -t 1
expect_fail_msg "deposit rejects empty cluster even with zero hours" "cluster must not be empty" run_cmd deposit -c "" -a gpuacct -t 0
expect_fail_msg "deposit rejects comma-separated accounts" "without commas" run_cmd deposit -c tcluster -a a,b -t 1
expect_fail_msg "deposit rejects comma-separated clusters" "without commas" run_cmd deposit -c c1,c2 -a gpuacct -t 1
expect_fail_msg "deposit rejects whitespace in account" "must not contain whitespace" run_cmd deposit -c tcluster -a "my acct" -t 1
expect_fail_msg "deposit rejects leading-dash cluster" "must not start with '-'" run_cmd deposit -c -evil -a gpuacct -t 1
expect_fail_msg "deposit rejects leading-dash account" "must not start with '-'" run_cmd deposit -c tcluster -a -evil -t 1
expect_fail_msg "deposit rejects leading-dash account even with zero hours" "must not start with '-'" run_cmd deposit -c tcluster -a -t -t 0
expect_fail_msg "deduct rejects empty cluster" "cluster must not be empty" run_cmd deduct -c "" -a gpuacct -t 1
expect_fail_msg "deduct rejects empty account" "account must not be empty" run_cmd deduct -c tcluster -a "" -t 1
expect_fail_msg "deduct rejects comma-separated accounts" "without commas" run_cmd deduct -c tcluster -a a,b -t 1
expect_fail_msg "deduct rejects comma-separated clusters" "without commas" run_cmd deduct -c c1,c2 -a gpuacct -t 1
expect_fail_msg "deduct rejects whitespace in cluster" "must not contain whitespace" run_cmd deduct -c "my cluster" -a gpuacct -t 1
expect_fail_msg "deduct rejects leading-dash cluster" "must not start with '-'" run_cmd deduct -c -evil -a gpuacct -t 1
expect_fail_msg "deduct rejects leading-dash account" "must not start with '-'" run_cmd deduct -c tcluster -a -evil -t 1

# Unsupported TRES on both deposit and deduct
init_state
expect_fail_msg "deposit rejects unsupported TRES" "unsupported TRES 'mem'" run_cmd deposit -c tcluster -a gpuacct -t 1 -r mem
expect_fail_msg "deduct rejects unsupported TRES" "unsupported TRES 'mem'" run_cmd deduct -c tcluster -a gpuacct -t 1 -r mem

# sbank_parse_hours edge cases and deposit zero-hour no-op
init_state
expect_ok "deposit zero hours is a no-op" run_cmd deposit -c tcluster -a gpuacct -t 0
assert_file "zero-hour deposit leaves CPU limit unchanged" "$TMP/state/cpu" 6000
expect_fail_msg "deposit rejects empty time" "time must be a positive base-10 integer" run_cmd deposit -c tcluster -a gpuacct -t ""
expect_fail_msg "deposit rejects negative time" "time must be a positive base-10 integer" run_cmd deposit -c tcluster -a gpuacct -t -1
expect_fail_msg "deposit rejects alphabetic time" "time must be a positive base-10 integer" run_cmd deposit -c tcluster -a gpuacct -t abc
expect_fail_msg "deduct rejects zero hours" "time must be greater than 0" run_cmd deduct -c tcluster -a gpuacct -t 0
expect_fail_msg "deduct rejects empty time" "time must be a positive base-10 integer" run_cmd deduct -c tcluster -a gpuacct -t ""
expect_fail_msg "deduct rejects negative time" "time must be a positive base-10 integer" run_cmd deduct -c tcluster -a gpuacct -t -1
expect_fail_msg "deduct rejects alphabetic time" "time must be a positive base-10 integer" run_cmd deduct -c tcluster -a gpuacct -t abc

# sbank_decimal_leq equal-length boundary tests (SBANK_MAX_HOURS and SBANK_MAX_INT)
init_state; echo 0 > "$TMP/state/cpu"
expect_ok "deposit accepts exact SBANK_MAX_HOURS boundary" run_cmd deposit -c tcluster -a gpuacct -t 153722867280912930
assert_file "SBANK_MAX_HOURS converts cleanly to minutes" "$TMP/state/cpu" 9223372036854775800
expect_fail_msg "deposit rejects SBANK_MAX_HOURS + 1 (equal-length >)" "time is too large to convert safely to minutes" run_cmd deposit -c tcluster -a gpuacct -t 153722867280912931

init_state; echo 9223372036854775747 > "$TMP/state/cpu"
expect_ok "CPU deposit reaches exact SBANK_MAX_INT boundary" run_cmd deposit -c tcluster -a gpuacct -t 1
assert_file "exact SBANK_MAX_INT limit stored" "$TMP/state/cpu" 9223372036854775807
expect_ok "sbank_validate_uint accepts exact SBANK_MAX_INT" run_common 'sbank_validate_uint 9223372036854775807 "boundary" && [ "$SBANK_UINT" = "9223372036854775807" ]'
expect_fail_msg "sbank_validate_uint rejects SBANK_MAX_INT + 1 (equal-length >)" "exceeds the largest value" run_common 'sbank_validate_uint 9223372036854775808 "boundary"'

# sbank_validate_uint empty string and leading-zero normalization
expect_fail_msg "sbank_validate_uint rejects empty string" "unexpected non-numeric empty-test ''" run_common 'sbank_validate_uint "" "empty-test"'
expect_ok "sbank_validate_uint normalizes leading-zero uint 05" run_common 'sbank_validate_uint "05" "leading-zero" && [ "$SBANK_UINT" = "5" ]'
expect_ok "sbank_validate_uint normalizes leading-zero uint 00" run_common 'sbank_validate_uint "00" "all-zero" && [ "$SBANK_UINT" = "0" ]'
init_state; echo 08 > "$TMP/state/cpu"
expect_ok "CPU deposit normalizes leading-zero Slurm value 08" run_cmd deposit -c tcluster -a gpuacct -t 1
assert_file "leading-zero CPU value 08 incremented cleanly" "$TMP/state/cpu" 68

# Partition-scoped association row ($2 == "" && $3 != "") ignored
init_state; touch "$TMP/state/assoc_extra_partition"; echo 6000 > "$TMP/state/gpu"
expect_ok "partition-scoped association row is ignored" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "account-level limit updated despite partition row" "$TMP/state/gpu" 6060

# CPU deduct on unset limit and over-deduction
init_state; echo unset > "$TMP/state/cpu"
expect_fail_msg "CPU deduct refuses unset (empty) limit" "CPU limit is unset" run_cmd deduct -c tcluster -a gpuacct -t 1
init_state; echo -1 > "$TMP/state/cpu"
expect_fail_msg "CPU deduct refuses unset (-1) limit" "CPU limit is unset" run_cmd deduct -c tcluster -a gpuacct -t 1
init_state; echo 120 > "$TMP/state/cpu"
expect_fail_msg "CPU deduct rejects over-deduction" "configured allocation is only 120 CPU-minutes" run_cmd deduct -c tcluster -a gpuacct -t 3
assert_file "over-deduct leaves CPU limit unchanged" "$TMP/state/cpu" 120

# Already-overdrawn GPU account (EXPECTED_LIMIT <= SBANK_GPU_COMMITTED) pre-refresh and post-refresh
init_state; echo 1000 > "$TMP/state/gpu"; echo 1200 > "$TMP/state/used"; echo 0 > "$TMP/state/run"
expect_fail_msg "GPU deduct reports 0 withdrawable on already-overdrawn account (pre-refresh)" "only 0 GPU-minutes are withdrawable" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "pre-refresh overdrawn deduct leaves limit unchanged" "$TMP/state/gpu" 1000
expect_ok "GPU deposit reduces deficit on already-overdrawn account" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "deposit on overdrawn account adds to configured limit" "$TMP/state/gpu" 1060

init_state; echo 1000 > "$TMP/state/gpu"; echo 500 > "$TMP/state/used"; echo 0 > "$TMP/state/run"; echo 600 > "$TMP/state/bump_run_after_first"
expect_fail_msg "GPU deduct reports 0 withdrawable when overdrawn post-refresh" "after refreshing running commitments; only 0 GPU-minutes are withdrawable" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "post-refresh overdrawn deduct leaves limit unchanged" "$TMP/state/gpu" 1000

# fail_sshare and fail_modify on CPU and GPU deduct
init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/fail_sshare"
expect_fail_msg "GPU deposit fails when sshare fails" "unable to read live usage from sshare" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
expect_fail_msg "GPU deduct fails when sshare fails" "unable to read live usage from sshare" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; touch "$TMP/state/fail_modify"
expect_fail_msg "CPU deposit propagates sacctmgr modify failure" "failed to update CPU limit" run_cmd deposit -c tcluster -a gpuacct -t 1
assert_file "failed CPU deposit leaves limit unchanged" "$TMP/state/cpu" 6000
expect_fail_msg "CPU deduct propagates sacctmgr modify failure" "failed to update CPU limit" run_cmd deduct -c tcluster -a gpuacct -t 1
assert_file "failed CPU deduct leaves limit unchanged" "$TMP/state/cpu" 6000

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/fail_modify"
expect_fail_msg "GPU deduct propagates sacctmgr modify failure" "failed to update gres/gpu limit" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "failed GPU deduct leaves limit unchanged" "$TMP/state/gpu" 6000

# Concurrent limit changes detected by verify helpers and read-back verification
init_state; echo 7000 > "$TMP/state/mutate_cpu_after_first"
expect_fail_msg "CPU deposit detects concurrent CPU value change" "CPU limit changed concurrently" run_cmd deposit -c tcluster -a gpuacct -t 1
assert_file "concurrent CPU change not overwritten by deposit" "$TMP/state/cpu" 7000

init_state; echo unset > "$TMP/state/mutate_cpu_after_first"
expect_fail_msg "CPU deposit detects concurrent CPU unset" "CPU limit became unset concurrently" run_cmd deposit -c tcluster -a gpuacct -t 1

init_state; echo 7000 > "$TMP/state/mutate_cpu_after_first"
expect_fail_msg "CPU deduct detects concurrent CPU value change" "CPU limit changed concurrently" run_cmd deduct -c tcluster -a gpuacct -t 1
assert_file "concurrent CPU change not overwritten by deduct" "$TMP/state/cpu" 7000

init_state; echo 6000 > "$TMP/state/gpu"; echo 7000 > "$TMP/state/mutate_gpu_after_first_sshare"
expect_fail_msg "GPU deposit detects concurrent GPU value change" "gres/gpu limit changed concurrently" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "concurrent GPU change not overwritten by deposit" "$TMP/state/gpu" 7000

init_state; echo 6000 > "$TMP/state/gpu"; echo unset > "$TMP/state/mutate_gpu_after_first_sshare"
expect_fail_msg "GPU deposit detects concurrent GPU unset" "gres/gpu limit became unset concurrently" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo 5000 > "$TMP/state/mutate_gpu_after_first_sshare"
expect_fail_msg "GPU initial deposit detects concurrent limit initialization" "gres/gpu limit changed while initializing the bank" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo 6000 > "$TMP/state/gpu"; echo 7000 > "$TMP/state/mutate_gpu_after_first_sshare"
expect_fail_msg "GPU deduct detects concurrent GPU value change" "gres/gpu limit changed concurrently" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu
assert_file "concurrent GPU change not overwritten by deduct" "$TMP/state/gpu" 7000

init_state; echo 6000 > "$TMP/state/gpu"; echo unset > "$TMP/state/mutate_gpu_after_first_sshare"
expect_fail_msg "GPU deduct detects concurrent GPU unset" "gres/gpu limit became unset concurrently" run_cmd deduct -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; touch "$TMP/state/ignore_modify"
expect_fail_msg "CPU verify_written detects mismatched read-back" "CPU update returned success but read-back was 6000, expected 6060" run_cmd deposit -c tcluster -a gpuacct -t 1

init_state; touch "$TMP/state/modify_writes_unset"
expect_fail_msg "CPU verify_written detects unset read-back" "CPU update returned success but the limit is now unset" run_cmd deposit -c tcluster -a gpuacct -t 1

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/ignore_modify"
expect_fail_msg "GPU verify_written detects mismatched read-back" "gres/gpu update returned success but read-back was 6000, expected 6060" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

init_state; echo 6000 > "$TMP/state/gpu"; touch "$TMP/state/modify_writes_unset"
expect_fail_msg "GPU verify_written detects unset read-back" "gres/gpu update returned success but the limit is now unset" run_cmd deposit -c tcluster -a gpuacct -t 1 -r gres/gpu

printf 'passed=%d failed=%d\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
