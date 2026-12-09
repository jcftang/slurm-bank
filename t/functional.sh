#!/usr/bin/env bash
set -u

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
SOURCE_DIR=${SBANK_TEST_SOURCE:-$REPO_ROOT/src}
TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/slurm-bank-test.XXXXXX")
trap 'rm -rf "$TMP_ROOT"' EXIT

FAKE_BIN="$TMP_ROOT/bin"
STAGED_SRC="$TMP_ROOT/src"
LOG="$TMP_ROOT/commands.log"
ERR="$TMP_ROOT/stderr"
ASSOC_LIMIT_STATE="$TMP_ROOT/assoc-limit"
mkdir -p "$FAKE_BIN" "$STAGED_SRC"
: > "$LOG"
printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"

export SBANK_TEST_LOG="$LOG"
export ASSOC_LIMIT_STATE
export FAKE_BALANCE=1000
export FAKE_DEFAULT_ACCOUNT=defaultacct
export FAKE_LOCAL_CLUSTER=localcluster
export FAKE_SACCT_ACCOUNT=refundacct
export FAKE_SACCT_CPUTIME=01:00:00
export FAKE_SINFO_OUTPUT=$'16 debug\n32 batch'
export SLURMBANK_LOCK_DIR="$TMP_ROOT/locks"

# Stage the production shell code so helper programs can be replaced without
# modifying the checkout. The real shFlags implementation is still used.
cp "$SOURCE_DIR/sbank" "$STAGED_SRC/"
cp "$SOURCE_DIR/sbank-common" "$STAGED_SRC/"
cp "$SOURCE_DIR/sbank-bank-common" "$STAGED_SRC/"
for command in balance cluster deduct deposit project refund submit time user version; do
    cp "$SOURCE_DIR/sbank-$command" "$STAGED_SRC/"
done
cp -L "$SOURCE_DIR/shflags" "$STAGED_SRC/shflags"
chmod +x "$STAGED_SRC/sbank"

cat > "$STAGED_SRC/_sbank-balance.pl" <<'EOF_HELPER'
#!/usr/bin/env bash
printf '_sbank-balance.pl %s\n' "$*" >> "$SBANK_TEST_LOG"
printf '%s\n' "${FAKE_BALANCE:-1000}"
EOF_HELPER
chmod +x "$STAGED_SRC/_sbank-balance.pl"

cat > "$STAGED_SRC/_sbank-common-cpu_hrs.pl" <<'EOF_HELPER'
#!/usr/bin/env bash
printf '_sbank-common-cpu_hrs.pl %s\n' "$*" >> "$SBANK_TEST_LOG"
printf '100\n'
EOF_HELPER
chmod +x "$STAGED_SRC/_sbank-common-cpu_hrs.pl"

cat > "$FAKE_BIN/sacctmgr" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sacctmgr %s\n' "$*" >> "$SBANK_TEST_LOG"
args="$*"
case "$args" in
    *"list associations"*"Format=Account,User,Partition,ParentName,ID,GrpCPUMins,GrpTRESMins%1000"*"WOPLimits"*)
        account=
        for arg in "$@"; do
            case "$arg" in
                Accounts=*) account=${arg#Accounts=} ;;
            esac
        done
        printf '%s|||root|42|%s|\n' "$account" "$(cat "$ASSOC_LIMIT_STATE")"
        ;;
    *"modify account"*"GrpCPUMins="*)
        for arg in "$@"; do
            case "$arg" in
                GrpCPUMins=*) printf '%s\n' "${arg#GrpCPUMins=}" > "$ASSOC_LIMIT_STATE" ;;
            esac
        done
        ;;
    *"list association cluster="*"format=Account,User,GrpCPUMins"*)
        if [ "${FAKE_OMIT_ROOT:-0}" != "1" ]; then
            printf 'ROOT||0|\n'
        fi
        printf 'project-a||6000|\nproject-a|alice|120|\nproject-b||12000|\n'
        if [ "${FAKE_INCLUDE_UNLIMITED:-0}" = "1" ]; then
            printf 'unlimited|||\n'
        fi
        ;;
    *"list accounts withassoc"*)
        filter_acct=
        filter_user=
        for arg in "$@"; do
            case "$arg" in
                accounts=*) filter_acct=$(printf '%s' "${arg#accounts=}" | tr '[:upper:]' '[:lower:]') ;;
                users=*) filter_user=${arg#users=} ;;
            esac
        done
        rows=()
        if [ "${FAKE_OMIT_ROOT:-0}" != "1" ]; then
            rows+=('ROOT|root|')
        fi
        rows+=('project-a|alice|' 'project-a|bob|' 'project-b|alice|' 'project-b|charlie|')
        for row in "${rows[@]}"; do
            row_acct=$(printf '%s' "${row%%|*}" | tr '[:upper:]' '[:lower:]')
            rest=${row#*|}
            row_user=${rest%%|*}
            if [ -n "$filter_acct" ] && [ "$row_acct" != "$filter_acct" ]; then
                continue
            fi
            if [ -n "$filter_user" ] && [ "$row_user" != "$filter_user" ]; then
                continue
            fi
            printf '%s\n' "$row"
        done
        ;;
    *"list associations"*"format=account,GrpCPUMins"*)
        printf 'testacct|%s|\n' "$(cat "$ASSOC_LIMIT_STATE")"
        ;;
    *"list associations"*"format=cluster%30,account%30"*)
        if [[ " $args " != *" -n "* ]]; then
            printf '                       Cluster                        Account\n'
        fi
        printf 'cluster-a account-a\ncluster-b account-b\ncluster-a account-a\n'
        ;;
    *"list cluster"*)
        printf ' cluster-a \n cluster-b \n'
        ;;
    *"list users"*"format=user%30,cluster%30,DefaultAccount%30"*)
        printf '                          User                        Cluster                       Def Acct\n'
        printf '                         alice                      cluster-a %30s\n' "${FAKE_DEFAULT_ACCOUNT-defaultacct}"
        ;;
    *"list users"*"format=DefaultAccount%30"*)
        printf '%s\n' "${FAKE_DEFAULT_ACCOUNT-defaultacct}"
        ;;
    *"list users"*)
        printf 'testuser testacct None\n'
        ;;
esac
EOF_FAKE
chmod +x "$FAKE_BIN/sacctmgr"

cat > "$FAKE_BIN/scontrol" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'scontrol %s\n' "$*" >> "$SBANK_TEST_LOG"
if [ "$*" = "show config" ]; then
    printf 'ClusterName = %s\n' "${FAKE_LOCAL_CLUSTER:-localcluster}"
fi
EOF_FAKE
chmod +x "$FAKE_BIN/scontrol"

cat > "$FAKE_BIN/sinfo" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sinfo %s\n' "$*" >> "$SBANK_TEST_LOG"
for arg in "$@"; do
    case "$arg" in
        null|-Mnull)
            printf 'sinfo mock error: literal null argument passed: %s\n' "$arg" >&2
            exit 1
            ;;
    esac
done
case "$*" in
    *"-o %C"*)
        if [ -n "${FAKE_SINFO_CPUS_OUTPUT+x}" ]; then
            printf '%s\n' "$FAKE_SINFO_CPUS_OUTPUT"
        elif [[ "$*" == *"-M all"* ]]; then
            printf 'CLUSTER: cluster-a\n0/0/0/16\nCLUSTER: cluster-b\n0/0/0/32\n'
        else
            printf '0/0/0/32\n'
        fi
        ;;
    *)
        printf '%s\n' "${FAKE_SINFO_OUTPUT:-16 debug}"
        ;;
esac
EOF_FAKE
chmod +x "$FAKE_BIN/sinfo"

cat > "$FAKE_BIN/sacct" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sacct %s\n' "$*" >> "$SBANK_TEST_LOG"
case "$*" in
    *account*)
        if [ -n "${FAKE_SACCT_ACCOUNT-refundacct}" ]; then
            printf '%s\n' "${FAKE_SACCT_ACCOUNT-refundacct}"
        fi
        ;;
    *cputime*)
        if [ -n "${FAKE_SACCT_CPUTIME-01:00:00}" ]; then
            printf '%s\n' "${FAKE_SACCT_CPUTIME-01:00:00}"
        fi
        ;;
    *elapsed*)
        if [ -n "${FAKE_SACCT_ELAPSED-01:00:00}" ]; then
            printf '%s\n' "${FAKE_SACCT_ELAPSED-01:00:00}"
        fi
        ;;
esac
EOF_FAKE
chmod +x "$FAKE_BIN/sacct"

cat > "$FAKE_BIN/sbatch" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sbatch %s\n' "$*" >> "$SBANK_TEST_LOG"
printf 'Submitted batch job 4242\n'
EOF_FAKE
chmod +x "$FAKE_BIN/sbatch"

cat > "$FAKE_BIN/sshare" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sshare %s\n' "$*" >> "$SBANK_TEST_LOG"
all_users=0
filter_user=
filter_accts=
while [ $# -gt 0 ]; do
    case "$1" in
        -a) all_users=1 ;;
        -u) shift; filter_user=${1:-} ;;
        -A) shift; filter_accts=$(printf '%s' "${1:-}" | tr '[:upper:]' '[:lower:]') ;;
    esac
    shift || break
done
if [ "$all_users" -eq 0 ] && [ -z "$filter_user" ]; then
    printf 'sshare mock error: expected -a or -u <user>\n' >&2
    exit 1
fi
rows=()
if [ "${FAKE_OMIT_ROOT:-0}" != "1" ]; then
    rows+=('ROOT||x|x|0|' 'ROOT|root|x|x|0|')
fi
rows+=(
    'project-a||x|x|36000|'
    'project-a|alice|x|x|7200|'
    'project-a|bob|x|x|3600|'
    'project-b||x|x|72000|'
    'project-b|alice|x|x|14400|'
    'project-b|charlie|x|x|18000|'
)
if [ "${FAKE_INCLUDE_UNLIMITED:-0}" = "1" ]; then
    rows+=('unlimited||x|x|3600|' 'unlimited|alice|x|x|1800|')
fi
for row in "${rows[@]}"; do
    row_acct=$(printf '%s' "${row%%|*}" | tr '[:upper:]' '[:lower:]')
    rest=${row#*|}
    row_user=${rest%%|*}
    if [ -n "$filter_accts" ]; then
        case ",$filter_accts," in
            *",$row_acct,"*) ;;
            *) continue ;;
        esac
    fi
    if [ "$all_users" -eq 0 ]; then
        if [ -n "$row_user" ] && [ "$row_user" != "$filter_user" ]; then
            continue
        fi
    fi
    printf '%s\n' "$row"
done
if [ "${FAKE_SSHARE_EXTRA_DELETED:-0}" = "1" ]; then
    printf 'deleted-acct||x|x|99999|\ndeleted-acct|ghost|x|x|99999|\n'
fi
EOF_FAKE
chmod +x "$FAKE_BIN/sshare"

cat > "$FAKE_BIN/sreport" <<'EOF_FAKE'
#!/usr/bin/env bash
printf 'sreport %s\n' "$*" >> "$SBANK_TEST_LOG"
accts=
for arg in "$@"; do
    case "$arg" in
        account=*) accts=${arg#account=} ;;
    esac
done
case "$accts" in
    PROJECT-A)
        printf 'localcluster|project-a||x|900|\nlocalcluster|project-a|alice|x|120|\nlocalcluster|project-a|bob|x|60|\n'
        ;;
    *)
        printf 'localcluster|project-a||x|900|\nlocalcluster|project-a|alice|x|120|\nlocalcluster|project-a|bob|x|60|\nlocalcluster|project-b||x|1200|\nlocalcluster|project-b|alice|x|240|\nlocalcluster|project-b|charlie|x|300|\n'
        ;;
esac
if [ "${FAKE_SREPORT_EXTRA_DELETED:-0}" = "1" ]; then
    printf 'localcluster|deleted-acct||x|999|\nlocalcluster|deleted-acct|ghost|x|999|\n'
fi
EOF_FAKE
chmod +x "$FAKE_BIN/sreport"

# The application uses bc for two simple arithmetic expressions. Keeping a
# fake here makes the suite independent of optional distro packages.
cat > "$FAKE_BIN/bc" <<'EOF_FAKE'
#!/usr/bin/env bash
expr=$(cat)
case "$expr" in
    *';'*) expr=${expr#*;} ;;
esac
awk "BEGIN { print $expr }"
EOF_FAKE
chmod +x "$FAKE_BIN/bc"

export PATH="$STAGED_SRC:$FAKE_BIN:/usr/bin:/bin"
SBANK="$STAGED_SRC/sbank"

TESTS=0
FAILURES=0
OUT=''
RC=0
STDERR=''

ok() {
    TESTS=$((TESTS + 1))
    printf 'ok %d - %s\n' "$TESTS" "$1"
}

not_ok() {
    TESTS=$((TESTS + 1))
    FAILURES=$((FAILURES + 1))
    printf 'not ok %d - %s\n' "$TESTS" "$1"
    [ $# -gt 1 ] && printf '  %s\n' "$2"
}

run() {
    : > "$ERR"
    set +e
    OUT=$("$@" 2>"$ERR")
    RC=$?
    set -e
    STDERR=$(cat "$ERR")
}

assert_eq() {
    local expected=$1 actual=$2 name=$3
    if [ "$actual" = "$expected" ]; then
        ok "$name"
    else
        not_ok "$name" "expected=[$expected] actual=[$actual]"
    fi
}

assert_rc() {
    local expected=$1 name=$2
    if [ "$RC" -eq "$expected" ]; then
        ok "$name"
    else
        not_ok "$name" "expected rc=$expected actual rc=$RC; stderr=[$STDERR]"
    fi
}

assert_contains() {
    local haystack=$1 needle=$2 name=$3
    if printf '%s' "$haystack" | grep -Fq -- "$needle"; then
        ok "$name"
    else
        not_ok "$name" "missing [$needle] in [$haystack]"
    fi
}

assert_not_contains() {
    local haystack=$1 needle=$2 name=$3
    if printf '%s' "$haystack" | grep -Fq -- "$needle"; then
        not_ok "$name" "unexpected [$needle] in [$haystack]"
    else
        ok "$name"
    fi
}

assert_log_contains() {
    local needle=$1 name=$2
    if grep -Fq -- "$needle" "$LOG"; then
        ok "$name"
    else
        not_ok "$name" "missing log entry [$needle]; log=[$(cat "$LOG")]"
    fi
}

assert_log_not_contains() {
    local needle=$1 name=$2
    if grep -Fq -- "$needle" "$LOG"; then
        not_ok "$name" "unexpected log entry [$needle]; log=[$(cat "$LOG")]"
    else
        ok "$name"
    fi
}

reset_log() {
    : > "$LOG"
}

make_job() {
    local file=$1
    shift
    {
        printf '#!/bin/bash\n'
        while [ $# -gt 0 ]; do
            printf '#SBATCH %s\n' "$1"
            shift
        done
        printf 'hostname\n'
    } > "$file"
}

printf 'TAP version 13\n'

run "$SBANK"
assert_rc 1 'top-level invocation without a command fails'
assert_contains "$OUT" 'Available commands are:' 'top-level usage lists commands'

run "$SBANK" does-not-exist
assert_rc 1 'unknown command fails'
assert_contains "$OUT" 'Available commands are:' 'unknown command prints usage'

run "$SBANK" common
assert_rc 1 'internal library sbank common is rejected by allowlist'
assert_contains "$OUT" 'Available commands are:' 'rejected common prints usage'

run "$SBANK" bank-common
assert_rc 1 'internal library sbank bank-common is rejected by allowlist'
assert_contains "$OUT" 'Available commands are:' 'rejected bank-common prints usage'

run "$SBANK" -d
assert_rc 1 'flag without subcommand fails cleanly'
assert_contains "$OUT" 'Available commands are:' 'flag without subcommand prints usage'

run "$SBANK" time nonexistent
assert_rc 1 'unknown subaction fails'
assert_contains "$STDERR" "Unknown subcommand: 'nonexistent'" 'unknown subaction reports error'

run "$SBANK" version
assert_rc 0 'version command succeeds'
assert_eq "$(sed 's/^slurm-bank-//' "$REPO_ROOT/VERSION")" "$OUT" 'version command reports expected version'

run "$SBANK" time calc -t 4-00:00:00
assert_eq '96' "$OUT" 'time calc handles days-hours:minutes:seconds'
run "$SBANK" time calc -t 2-03:15
assert_eq '51' "$OUT" 'time calc handles days-hours:minutes'
run "$SBANK" time calc -t 2-03
assert_eq '51' "$OUT" 'time calc handles days-hours'
run "$SBANK" time calc -t 03:01:00
assert_eq '3' "$OUT" 'time calc handles hours:minutes:seconds'
run "$SBANK" time calc -t 61:00
assert_eq '1' "$OUT" 'time calc handles minutes:seconds'
run "$SBANK" time calc -t 60
assert_eq '1' "$OUT" 'time calc handles minutes'
run "$SBANK" time calc -t 1
assert_eq '1' "$OUT" 'time calc rounds a sub-hour request up to one hour'
run "$SBANK" time calc -t notatime
assert_rc 1 'time calc rejects invalid time format'
assert_contains "$STDERR" 'invalid time format: notatime' 'time calc explains invalid time format'
if printf '%s\n' "$OUT" | grep -qx '1'; then
    not_ok 'time calc does not emit fallback 1 on invalid time' "unexpected standalone 1 line in [$OUT]"
else
    ok 'time calc does not emit fallback 1 on invalid time'
fi
run env LC_NUMERIC=de_DE.UTF-8 "$SBANK" time calc -t 03:01:00
assert_rc 0 'time calc succeeds under comma-decimal LC_NUMERIC'
assert_eq '3' "$OUT" 'time calc computes expected hours under LC_NUMERIC=de_DE.UTF-8'

run "$SBANK" time estimate -n 32 -t 4
assert_eq '128' "$OUT" 'time estimate computes task-hours'
run "$SBANK" time estimate -n 4 -c 2 -t 3
assert_rc 0 'time estimate succeeds with tasks and cores'
assert_eq '24' "$OUT" 'time estimate multiplies ntasks, cores, and time'
run "$SBANK" time estimate -N 2 -c 8 -t 3
assert_eq '48' "$OUT" 'time estimate computes node core-hours'
run "$SBANK" time estimate -N 2 -t 1
assert_eq '64' "$OUT" 'time estimate discovers cores per node when omitted'
run "$SBANK" time estimate -N 2 -n 4 -t 1
assert_rc 1 'time estimate rejects conflicting nodes and tasks'
assert_contains "$STDERR" 'Cannot specify both --nodes and --ntasks' 'time estimate explains node/task conflict'
run "$SBANK" time estimate -h
assert_contains "$STDERR" 'USAGE: sbank time estimate' 'time estimate -h prints shflags usage'
assert_not_contains "$STDERR" 'flags:ERROR' 'time estimate -h produces no shflags parse errors'
run "$SBANK" time estimate -t 1
assert_rc 1 'time estimate rejects requests without nodes or tasks'
run "$SBANK" time estimate -n 2 -t 0
assert_rc 1 'time estimate rejects zero time'

JOB_TASKS="$TMP_ROOT/job-tasks.sh"
make_job "$JOB_TASKS" '-t 02:00:00' '-n 4' '-A testacct'
run "$SBANK" time estimatescript -s "$JOB_TASKS"
assert_eq '8' "$OUT" 'time estimatescript computes task-based script cost'

JOB_NODES="$TMP_ROOT/job-nodes.sh"
make_job "$JOB_NODES" '-t 01:00:00' '-N 2' '-c 8' '-A testacct'
run "$SBANK" time estimatescript -s "$JOB_NODES"
assert_eq '16' "$OUT" 'time estimatescript computes node-based script cost'

JOB_LONG="$TMP_ROOT/job-long.sh"
cat > "$JOB_LONG" <<'EOF_JOB'
#!/bin/bash
#SBATCH --time=02:00:00 # walltime comment
#SBATCH   --ntasks=4    # tasks comment
#SBATCH --cpus-per-task=2 # cpus comment
#SBATCH --account=testacct # account comment

echo "body starts"
#SBATCH -n 999
EOF_JOB
run "$SBANK" time estimatescript -s "$JOB_LONG"
assert_rc 0 'time estimatescript parses long flags and inline comments'
assert_eq '16' "$OUT" 'time estimatescript multiplies ntasks*cpus*time and stops at body'
run "$SBANK" time estimatescript -s "$JOB_LONG" -v
assert_rc 0 'time estimatescript -v succeeds'
assert_contains "$OUT" 'Requested hours = 16' 'time estimatescript -v prints formatted requested hours'

JOB_MISSING_SIZE="$TMP_ROOT/job-missing-size.sh"
make_job "$JOB_MISSING_SIZE" '-t 01:00:00' '-A testacct'
run "$SBANK" time estimatescript -s "$JOB_MISSING_SIZE"
assert_rc 1 'time estimatescript rejects script missing both -n and -N'
assert_contains "$STDERR" 'at least one of tasks (-n) or nodes (-N)' 'time estimatescript explains missing size'

run "$SBANK" time estimatescript -s "$TMP_ROOT/missing.sh"
assert_rc 1 'time estimatescript rejects missing files'

reset_log
run "$SBANK" cluster list
assert_eq 'localcluster' "$OUT" 'cluster list returns local cluster'
assert_log_contains 'scontrol show config' 'cluster list queries scontrol'

reset_log
run "$SBANK" cluster list -a
assert_contains "$OUT" 'cluster-a' 'cluster list --all includes first accounting cluster'
assert_contains "$OUT" 'cluster-b' 'cluster list --all includes second accounting cluster'
assert_log_contains 'sacctmgr -n list cluster format=cluster%30' 'cluster list --all queries sacctmgr'

reset_log
run "$SBANK" cluster cpupernode
assert_rc 0 'cluster cpupernode succeeds without passing null to sinfo'
assert_eq '32' "$OUT" 'cluster cpupernode returns maximum by default'
run "$SBANK" cluster cpupernode -m
assert_eq '16' "$OUT" 'cluster cpupernode --min returns minimum'
run "$SBANK" cluster cpupernode -c remote
assert_log_contains 'sinfo -h --format %c %P -Mremote' 'cluster cpupernode forwards cluster selection'
FAKE_SINFO_OUTPUT=$'8+ debug\n16+ batch' run "$SBANK" cluster cpupernode
assert_rc 0 'cluster cpupernode strips trailing plus from sinfo %c'
assert_eq '16' "$OUT" 'cluster cpupernode parses max from 8+/16+ sinfo output'
FAKE_SINFO_OUTPUT=$'8+ debug\n16+ batch' run "$SBANK" cluster cpupernode -m
assert_eq '8' "$OUT" 'cluster cpupernode --min parses min from 8+/16+ sinfo output'

reset_log
run "$SBANK" cluster create -c newcluster
assert_rc 0 'cluster create succeeds with fake accounting backend'
assert_log_contains 'sacctmgr -i create cluster newcluster' 'cluster create emits expected sacctmgr mutation'
run "$SBANK" cluster delete -c newcluster
assert_log_contains 'sacctmgr -i delete cluster newcluster' 'cluster delete emits expected sacctmgr mutation'

reset_log
run "$SBANK" cluster cpuhrs -c remote
assert_log_contains '_sbank-common-cpu_hrs.pl -t hours -i year -M remote' 'cluster cpuhrs reports yearly usage'
assert_log_contains '_sbank-common-cpu_hrs.pl -t hours -i month -M remote' 'cluster cpuhrs reports monthly usage'
assert_log_contains '_sbank-common-cpu_hrs.pl -t hours -i week -M remote' 'cluster cpuhrs reports weekly usage'
assert_log_contains '_sbank-common-cpu_hrs.pl -t hours -i day -M remote' 'cluster cpuhrs reports daily usage'

reset_log
run "$SBANK" project create -c cluster-a -a project-a
assert_log_contains 'sacctmgr -i add account project-a cluster=cluster-a parent=root GrpCPUMins=0' 'project create initializes zero-minute account'
run "$SBANK" project delete -c cluster-a -a project-a
assert_log_contains 'sacctmgr -i delete account project-a cluster=cluster-a parent=root' 'project delete removes expected account'
run "$SBANK" project expire -c cluster-a -a project-a
assert_log_contains 'sacctmgr -i modify account account=project-a set GrpCPUMins=0 where cluster=cluster-a' 'project expire zeroes account limit'

reset_log
run "$SBANK" project useradd -c cluster-a -a project-a -u alice
assert_log_contains 'sacctmgr -i add user alice account=project-a cluster=cluster-a' 'project useradd creates association'
assert_log_contains 'sacctmgr -i update users set DefaultAccount=project-a where user=alice cluster=cluster-a' 'project useradd sets default account by default'
reset_log
run "$SBANK" project useradd -c cluster-a -a project-a -u alice -s
assert_rc 0 'project useradd -s succeeds'
assert_log_contains 'sacctmgr -i add user alice account=project-a cluster=cluster-a' 'project useradd -s still creates association'
assert_log_not_contains 'update users' 'project useradd -s skips DefaultAccount update'
run "$SBANK" project userdel -c cluster-a -a project-a -u alice
assert_log_contains 'sacctmgr -i delete user alice account=project-a cluster=cluster-a' 'project userdel removes association'

reset_log
run "$SBANK" project list -c cluster-a
assert_contains "$OUT" 'cluster-a account-a' 'project list returns accounting associations'
assert_log_contains 'cluster=cluster-a' 'project list filters by cluster'
assert_eq '2' "$(printf '%s\n' "$OUT" | wc -l | tr -d ' ')" 'project list deduplicates associations via sort -u'
reset_log
run "$SBANK" project list -c cluster-a -v
assert_rc 0 'project list -v succeeds'
assert_contains "$OUT" 'Cluster' 'project list -v includes header output'
assert_log_not_contains ' -n ' 'project list -v omits -n flag'

reset_log
run "$SBANK" user create -c cluster-a -a project-a -u alice
assert_log_contains 'sacctmgr -i add user cluster=cluster-a name=alice account=project-a' 'user create emits expected sacctmgr mutation'
run "$SBANK" user list -c cluster-a -a project-a -u alice
assert_contains "$OUT" 'testuser testacct None' 'user list returns fake user data'
assert_log_contains 'cluster=cluster-a' 'user list forwards cluster filter'
assert_log_contains 'DefaultAccount=project-a' 'user list forwards account filter'
assert_log_contains 'names=alice' 'user list forwards username filter'

reset_log
run "$SBANK" user account -u alice
assert_rc 0 'user account non-verbose succeeds'
assert_eq 'defaultacct' "$OUT" 'user account returns trimmed default account'
assert_log_contains 'sacctmgr -nP list users names=alice format=DefaultAccount%30' 'user account uses -nP in non-verbose mode'
reset_log
run "$SBANK" user account -c cluster-a -u alice
assert_rc 0 'user account with cluster filter succeeds'
assert_log_contains 'sacctmgr -nP list users withassoc cluster=cluster-a names=alice format=DefaultAccount%30' 'user account uses withassoc when cluster specified'
reset_log
run "$SBANK" user account -v -c cluster-a -u alice
assert_rc 0 'user account -v succeeds'
assert_contains "$OUT" 'Def Acct' 'user account -v prints verbose header'
assert_log_contains 'sacctmgr list users withassoc cluster=cluster-a names=alice format=user%30,cluster%30,DefaultAccount%30' 'user account -v queries withassoc verbose format'
reset_log
OLD_USER=${USER:-}
export USER=bob
run "$SBANK" user account
export USER=$OLD_USER
assert_log_contains 'names=bob' 'user account falls back to current USER'

printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"
reset_log
run "$SBANK" deposit -c cluster-a -a project-a -t 2
assert_rc 0 'deposit succeeds'
assert_log_contains 'sacctmgr -i modify account account=project-a set GrpCPUMins=240 where cluster=cluster-a' 'deposit adds hours converted to minutes'

reset_log
run "$SBANK" deposit -c cluster-a -a project-a -t 0
assert_rc 0 'zero-hour deposit is a no-op'
assert_log_not_contains 'modify account' 'zero-hour deposit does not mutate accounting limit'

printf '%s\n' 300 > "$ASSOC_LIMIT_STATE"
reset_log
run "$SBANK" deduct -c cluster-a -a project-a -t 2
assert_log_contains 'sacctmgr -i modify account account=project-a set GrpCPUMins=180 where cluster=cluster-a' 'deduct subtracts hours converted to minutes'

reset_log
run "$SBANK" deposit -c cluster-a -a '' -t 1
assert_rc 1 'deposit rejects empty account through real shflags'
assert_log_not_contains 'modify account' 'deposit with empty account does not mutate accounting limit'

reset_log
run "$SBANK" deposit -c '' -a project-a -t 1
assert_rc 1 'deposit rejects empty cluster through real shflags'
assert_log_not_contains 'modify account' 'deposit with empty cluster does not mutate accounting limit'

reset_log
run "$SBANK" deposit -c cluster-a -a -evil -t 1
assert_rc 1 'deposit rejects leading-dash account through real shflags'
assert_contains "$STDERR" "must not start with '-'" 'deposit explains leading-dash account error'
assert_log_not_contains 'modify account' 'deposit with leading-dash account does not mutate accounting limit'

reset_log
run "$SBANK" deposit -c -evil -a project-a -t 1
assert_rc 1 'deposit rejects leading-dash cluster through real shflags'
assert_contains "$STDERR" "must not start with '-'" 'deposit explains leading-dash cluster error'
assert_log_not_contains 'modify account' 'deposit with leading-dash cluster does not mutate accounting limit'

reset_log
run "$SBANK" deduct -c cluster-a -a '' -t 1
assert_rc 1 'deduct rejects empty account through real shflags'
assert_log_not_contains 'modify account' 'deduct with empty account does not mutate accounting limit'

reset_log
run "$SBANK" deduct -c cluster-a -a -evil -t 1
assert_rc 1 'deduct rejects leading-dash account through real shflags'
assert_contains "$STDERR" "must not start with '-'" 'deduct explains leading-dash account error'
assert_log_not_contains 'modify account' 'deduct with leading-dash account does not mutate accounting limit'

reset_log
run "$SBANK" deduct -c -evil -a project-a -t 1
assert_rc 1 'deduct rejects leading-dash cluster through real shflags'
assert_contains "$STDERR" "must not start with '-'" 'deduct explains leading-dash cluster error'
assert_log_not_contains 'modify account' 'deduct with leading-dash cluster does not mutate accounting limit'

export FAKE_BALANCE=1000
reset_log
run "$SBANK" balance statement -c cluster-a -a project-a -u alice -s 2026-01-01 -A -U
assert_eq '1000' "$OUT" 'balance statement returns helper result'
assert_log_contains '_sbank-balance.pl -c cluster-a -a project-a -u alice -s 2026-01-01 -A -U' 'balance statement forwards all filters'

reset_log
run "$SBANK" balance request -c cluster-a -a project-a -t 250
assert_rc 0 'balance request succeeds when balance is sufficient'
assert_eq '750' "$OUT" 'balance request returns post-request balance'
assert_log_contains '_sbank-balance.pl -c cluster-a -b project-a' 'balance request forwards cluster to balance helper'

run "$SBANK" balance request -c cluster-a -a project-a -t 1000
assert_rc 0 'balance request succeeds when post-request balance is exactly zero'
assert_eq '0' "$OUT" 'balance request returns zero on exact balance match'
assert_not_contains "$STDERR" 'does not have enough time' 'balance request emits no warning when balance_post == 0'

run "$SBANK" balance request -c cluster-a -a project-a -t 1200
assert_rc 1 'balance request returns non-zero when insufficient'
assert_eq '-200' "$OUT" 'balance request still prints negative balance when insufficient'
assert_contains "$STDERR" 'does not have enough time' 'balance request warns when insufficient'

run "$SBANK" balance request -c cluster-a -a project-a -t 1200 -v
assert_rc 1 'balance request -v returns non-zero when insufficient'
assert_contains "$OUT" "job won't run successfully" 'balance request -v prints warning with fixed spelling'

export FAKE_DEFAULT_ACCOUNT=defaultacct
export FAKE_LOCAL_CLUSTER=localcluster
run "$SBANK" balance request -t 100
assert_rc 0 'balance request with default account succeeds'
assert_eq '900' "$OUT" 'balance request discovers default account and local cluster'
assert_contains "$STDERR" 'using default: defaultacct' 'balance request reports default-account fallback'

FAKE_DEFAULT_ACCOUNT='                              ' run "$SBANK" balance request -t 100
assert_rc 1 'balance request fails cleanly on 30-space empty default account'
assert_contains "$STDERR" 'no default account configured' 'balance request explains missing default account'

export FAKE_BALANCE=100
run "$SBANK" balance checkscript -c cluster-a -s "$JOB_TASKS"
assert_rc 0 'balance checkscript succeeds for task script'
assert_eq '92' "$OUT" 'balance checkscript estimates script and checks remaining balance'

JOB_NODES_ONLY="$TMP_ROOT/job-nodes-only.sh"
make_job "$JOB_NODES_ONLY" '-t 01:00:00' '-N 2' '-A testacct'
run "$SBANK" balance checkscript -c cluster-a -s "$JOB_NODES_ONLY"
assert_rc 0 'balance checkscript succeeds for -N-only script'
assert_eq '36' "$OUT" 'balance checkscript uses cpupernode for -N-only script'

JOB_TASKS_CPUS="$TMP_ROOT/job-tasks-cpus.sh"
make_job "$JOB_TASKS_CPUS" '-t 02:00:00' '-n 4' '-c 2' '-A testacct'
run "$SBANK" balance checkscript -c cluster-a -s "$JOB_TASKS_CPUS"
assert_rc 0 'balance checkscript succeeds for -n + -c script'
assert_eq '84' "$OUT" 'balance checkscript multiplies ntasks and cpus-per-task'

run "$SBANK" balance checkscript -c cluster-a -s "$JOB_LONG"
assert_rc 0 'balance checkscript parses long #SBATCH flags and inline comments'
assert_eq '84' "$OUT" 'balance checkscript computes long-flag script balance and stops at body'

run "$SBANK" balance checkscript -c cluster-a -s "$JOB_MISSING_SIZE"
assert_rc 1 'balance checkscript rejects script missing both -n and -N'
assert_contains "$STDERR" 'at least one of tasks (-n) or nodes (-N)' 'balance checkscript explains missing size'

export FAKE_BALANCE=100
reset_log
run "$SBANK" submit -s "$JOB_TASKS"
assert_rc 0 'submit completes when mock balance check succeeds'
assert_log_contains 'sbatch ' 'submit invokes sbatch'
assert_log_contains "$JOB_TASKS" 'submit passes script path to backend commands'

export FAKE_BALANCE=1
reset_log
run "$SBANK" submit -s "$JOB_TASKS"
assert_rc 1 'submit aborts when balance checkscript fails'
assert_log_not_contains 'sbatch ' 'submit does not invoke sbatch on insufficient balance'

printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"
export FAKE_SACCT_CPUTIME=01:00:00
reset_log
run "$SBANK" refund job -a project-a -j 123
assert_rc 0 'refund with explicit account succeeds'
assert_log_contains 'sacct -X -P -n --format cputime -j 123' 'refund reads job CPUTime'
assert_log_contains 'set GrpCPUMins=180 where cluster=localcluster' 'refund deposits CPUTime hours into local cluster account'

printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"
export FAKE_SACCT_ACCOUNT=refundacct
export FAKE_SACCT_CPUTIME=01:00:00
reset_log
run "$SBANK" refund job -j 456
assert_rc 0 'refund with discovered account succeeds'
assert_log_contains 'sacct -X -P -n --format account -j 456' 'refund discovers account from job when omitted'
assert_log_contains 'account=refundacct set GrpCPUMins=180 where cluster=localcluster' 'refund credits discovered job account'

printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"
reset_log
FAKE_SACCT_CPUTIME=$'04:00:00\n00:30:00' run "$SBANK" refund job -c remotecluster -a project-a -j 789
assert_rc 0 'refund with explicit cluster and multi-hour CPUTime succeeds'
assert_log_contains 'sacct -X -P -n -M remotecluster --format cputime -j 789' 'refund forwards -M cluster to sacct'
assert_log_contains 'account=project-a set GrpCPUMins=360 where cluster=remotecluster' 'refund credits multi-hour CPUTime to remote cluster'

printf '%s\n' 120 > "$ASSOC_LIMIT_STATE"
reset_log
FAKE_SACCT_CPUTIME='' run "$SBANK" refund job -a project-a -j 999
assert_rc 1 'refund fails cleanly when job is missing from sacct'
assert_contains "$STDERR" 'not found or has no CPUTime' 'refund explains missing job CPUTime'
assert_log_not_contains 'modify account' 'refund does not mutate account when job is missing'

run "$SBANK" refund job -j 0
assert_rc 1 'refund rejects non-positive job ids'

# Exercise the real Perl balance helper with deterministic Slurm command data.
BALANCE_HELPER="$SOURCE_DIR/_sbank-balance.pl"
reset_log
run perl "$BALANCE_HELPER" -c localcluster -b project-a
assert_rc 0 'Perl balance helper raw-balance query succeeds'
assert_eq '90' "$OUT" 'Perl balance helper converts minute limit and ignores per-user GrpCPUMins row'
assert_log_contains 'format=Account,User,GrpCPUMins' 'Perl balance helper queries Account,User,GrpCPUMins'

run perl "$BALANCE_HELPER" -c localcluster -a project-a -u alice
assert_rc 0 'Perl balance helper named-account report succeeds'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper normalizes account names'
assert_contains "$OUT" 'alice *' 'Perl balance helper highlights selected user in -a -u mode'
assert_contains "$OUT" 'bob' 'Perl balance helper includes second account user'
assert_contains "$OUT" '100' 'Perl balance helper formats account limit in hours'
assert_contains "$OUT" '90' 'Perl balance helper formats available hours'

run perl "$BALANCE_HELPER" -c localcluster -u alice
assert_rc 0 'Perl balance helper default scenario (all users in user accounts) succeeds'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper default scenario includes PROJECT-A'
assert_contains "$OUT" 'PROJECT-B' 'Perl balance helper default scenario includes PROJECT-B'
assert_contains "$OUT" 'alice *' 'Perl balance helper default scenario highlights selected user'
assert_contains "$OUT" 'bob' 'Perl balance helper default scenario includes peer user bob'
assert_contains "$OUT" 'charlie' 'Perl balance helper default scenario includes peer user charlie'
assert_not_contains "$OUT" 'ROOT' 'Perl balance helper default scenario excludes unrelated ROOT account'

run perl "$BALANCE_HELPER" -c localcluster -A
assert_rc 0 'Perl balance helper all-account report succeeds'
assert_contains "$OUT" 'PROJECT-B' 'Perl balance helper reports multiple accounts'
assert_contains "$OUT" 'charlie' 'Perl balance helper reports users across accounts'

FAKE_OMIT_ROOT=1 run perl "$BALANCE_HELPER" -c localcluster -A
assert_rc 0 'Perl balance helper -A succeeds when ROOT account is absent'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper -A without ROOT prints PROJECT-A'
assert_contains "$OUT" 'PROJECT-B' 'Perl balance helper -A without ROOT prints PROJECT-B'
assert_contains "$(printf '%s\n' "$OUT" | sed -n '3p')" 'PROJECT-A' 'Perl balance helper -A without ROOT emits no phantom blank row'

reset_log
run perl "$BALANCE_HELPER" -c localcluster -u alice -U
assert_rc 0 'Perl balance helper user-only report succeeds'
assert_contains "$OUT" 'alice' 'Perl balance helper user-only report includes selected user'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper user-only report includes first membership'
assert_contains "$OUT" 'PROJECT-B' 'Perl balance helper user-only report includes second membership'
assert_not_contains "$OUT" 'bob' 'Perl balance helper -U -u alice excludes bob'
assert_log_contains 'sshare -hp -M localcluster -u alice -A PROJECT-A,PROJECT-B' 'Perl balance helper -U passes -u to sshare'

reset_log
run perl "$BALANCE_HELPER" -c localcluster -u bob -U
assert_rc 0 'Perl balance helper -U -u bob succeeds'
assert_contains "$OUT" 'bob' 'Perl balance helper -U -u bob includes bob'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper -U -u bob includes PROJECT-A'
assert_not_contains "$OUT" 'alice' 'Perl balance helper -U -u bob excludes alice'
assert_not_contains "$OUT" 'PROJECT-B' 'Perl balance helper -U -u bob excludes PROJECT-B'
assert_log_contains 'sshare -hp -M localcluster -u bob -A PROJECT-A' 'Perl balance helper -U -u bob filters sshare by bob'

reset_log
run perl "$BALANCE_HELPER" -c localcluster -U -a project-a -u alice
assert_rc 0 'Perl balance helper -U -a project-a succeeds'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper -U -a includes requested account'
assert_contains "$OUT" 'alice' 'Perl balance helper -U -a includes selected user'
assert_not_contains "$OUT" 'bob' 'Perl balance helper -U -a excludes other users in account'
assert_not_contains "$OUT" 'PROJECT-B' 'Perl balance helper -U -a excludes other accounts'
assert_log_contains 'accounts=PROJECT-A users=alice' 'Perl balance helper -U -a queries sacctmgr with account and user'
assert_log_contains 'sshare -hp -M localcluster -u alice -A PROJECT-A' 'Perl balance helper -U -a queries sshare with -u and -A'

run perl "$BALANCE_HELPER" -c localcluster -U -a project-a -u charlie
if [ "$RC" -ne 0 ]; then ok 'Perl balance helper -U -a rejects non-member user'; else not_ok 'Perl balance helper -U -a rejects non-member user' 'expected non-zero status'; fi
assert_contains "$STDERR" "has no association with account 'PROJECT-A'" 'Perl balance helper -U -a explains missing association'

reset_log
run perl "$BALANCE_HELPER" -c localcluster -a project-a -s 2026-01-01
assert_rc 0 'Perl balance helper historical sreport mode succeeds'
assert_contains "$OUT" 'User/Account Utilisation' 'Perl balance helper historical mode uses historical header'
assert_contains "$OUT" 'alice' 'Perl balance helper historical mode parses user usage'
assert_log_contains 'sreport -t minutes -np cluster AccountUtilizationByUser' 'Perl balance helper invokes sreport for historical mode'

run perl "$BALANCE_HELPER" -c localcluster -U -u alice -s 2026-01-01
assert_rc 0 'Perl balance helper -U -s historical user-only report succeeds'
assert_contains "$OUT" 'User/Account Utilisation' 'Perl balance helper -U -s uses historical header'
assert_contains "$OUT" 'alice' 'Perl balance helper -U -s includes selected user'
assert_contains "$OUT" 'PROJECT-A' 'Perl balance helper -U -s includes PROJECT-A'
assert_contains "$OUT" 'PROJECT-B' 'Perl balance helper -U -s includes PROJECT-B'
assert_not_contains "$OUT" 'bob' 'Perl balance helper -U -s excludes bob'
assert_not_contains "$OUT" 'charlie' 'Perl balance helper -U -s excludes charlie'

FAKE_SSHARE_EXTRA_DELETED=1 run perl "$BALANCE_HELPER" -c localcluster -A
assert_rc 0 'Perl balance helper ignores deleted account rows in sshare'
assert_not_contains "$OUT" 'DELETED-ACCT' 'Perl balance helper filters deleted account from sshare output'
assert_not_contains "$OUT" 'ghost' 'Perl balance helper filters deleted account user from sshare output'

FAKE_SREPORT_EXTRA_DELETED=1 run perl "$BALANCE_HELPER" -c localcluster -A -s 2026-01-01
assert_rc 0 'Perl balance helper ignores deleted account rows in sreport'
assert_not_contains "$OUT" 'DELETED-ACCT' 'Perl balance helper filters deleted account from sreport output'
assert_not_contains "$OUT" 'ghost' 'Perl balance helper filters deleted account user from sreport output'

FAKE_INCLUDE_UNLIMITED=1 run perl "$BALANCE_HELPER" -c localcluster -b unlimited
assert_rc 0 'Perl balance helper -b on unlimited account succeeds'
assert_eq 'N/A' "$OUT" 'Perl balance helper -b reports N/A for unlimited account'

run perl "$BALANCE_HELPER" -c localcluster -b missing
if [ "$RC" -ne 0 ]; then ok 'Perl balance helper rejects unknown accounts'; else not_ok 'Perl balance helper rejects unknown accounts' 'expected non-zero status'; fi
assert_contains "$STDERR" "account 'MISSING' doesn't exist" 'Perl balance helper explains unknown-account error'

run perl "$BALANCE_HELPER" -c localcluster -b project-a -s 2026-01-01
if [ "$RC" -ne 0 ]; then ok 'Perl balance helper rejects historical raw-balance mode'; else not_ok 'Perl balance helper rejects historical raw-balance mode' 'expected non-zero status'; fi
assert_contains "$STDERR" "doesn't make sense for the unformatted balance query" 'Perl balance helper explains incompatible options'

run perl "$BALANCE_HELPER" -c 'localcluster;id' -b project-a
if [ "$RC" -ne 0 ]; then ok 'Perl balance helper rejects command injection on -c'; else not_ok 'Perl balance helper rejects command injection on -c' 'expected non-zero status'; fi
assert_contains "$STDERR" 'invalid cluster name' 'Perl balance helper reports invalid cluster name'

run perl "$BALANCE_HELPER" -c localcluster -u 'alice;id' -U
if [ "$RC" -ne 0 ]; then ok 'Perl balance helper rejects command injection on -u'; else not_ok 'Perl balance helper rejects command injection on -u' 'expected non-zero status'; fi
assert_contains "$STDERR" 'invalid username' 'Perl balance helper reports invalid username'

CPU_HELPER="$SOURCE_DIR/_sbank-common-cpu_hrs.pl"
run perl "$CPU_HELPER" -M localcluster -i day -t hours
assert_rc 0 'CPU-hours helper day report succeeds'
assert_contains "$OUT" 'Cores =     32' 'CPU-hours helper parses total core count'
assert_contains "$OUT" 'Period = day' 'CPU-hours helper reports requested interval'
assert_contains "$OUT" '768 hrs' 'CPU-hours helper calculates daily available CPU hours'

run perl "$CPU_HELPER" -M localcluster -p debug -i week -t minutes
assert_rc 0 'CPU-hours helper week/minutes report succeeds'
assert_contains "$OUT" 'Partition = debug' 'CPU-hours helper forwards and reports partition'
assert_contains "$OUT" '322,560 mins' 'CPU-hours helper formats weekly CPU minutes'

run perl "$CPU_HELPER" -M localcluster -i month -t seconds
assert_rc 0 'CPU-hours helper month/seconds report succeeds'
assert_contains "$OUT" 'Period = month' 'CPU-hours helper reports month interval'
assert_contains "$OUT" '82,944,000 secs' 'CPU-hours helper calculates monthly available CPU seconds'

run perl "$CPU_HELPER" -M localcluster -i year -t all
assert_rc 0 'CPU-hours helper year/all report succeeds'
assert_contains "$OUT" 'Period = year' 'CPU-hours helper reports year interval'
assert_contains "$OUT" '280,320 hrs' 'CPU-hours helper calculates yearly hours in all mode'
assert_contains "$OUT" '16,819,200 mins' 'CPU-hours helper calculates yearly minutes in all mode'
assert_contains "$OUT" '1,009,152,000 secs' 'CPU-hours helper calculates yearly seconds in all mode'

run perl "$CPU_HELPER" -M all -i day -t hours
assert_rc 0 'CPU-hours helper multi-cluster report succeeds'
assert_contains "$OUT" 'Cluster = cluster-a' 'CPU-hours helper parses first federated cluster'
assert_contains "$OUT" 'Cluster = cluster-b' 'CPU-hours helper parses second federated cluster'
assert_contains "$OUT" '384 hrs' 'CPU-hours helper calculates first cluster capacity'
assert_contains "$OUT" '768 hrs' 'CPU-hours helper calculates second cluster capacity'

run perl "$CPU_HELPER" -M localcluster -i century -t hours
if [ "$RC" -ne 0 ]; then ok 'CPU-hours helper rejects invalid interval'; else not_ok 'CPU-hours helper rejects invalid interval' 'expected non-zero status'; fi
assert_contains "$OUT" 'Usage:' 'CPU-hours helper prints usage on invalid interval'

run perl "$CPU_HELPER" -M localcluster -i day -t fortnights
if [ "$RC" -ne 0 ]; then ok 'CPU-hours helper rejects invalid display period'; else not_ok 'CPU-hours helper rejects invalid display period' 'expected non-zero status'; fi
assert_contains "$OUT" 'Usage:' 'CPU-hours helper prints usage on invalid display period'

FAKE_SINFO_CPUS_OUTPUT=$'CLUSTER: cluster-a\n0/0/0/16\nCLUSTER: cluster-b\nMALFORMED' run perl "$CPU_HELPER" -M all -i day -t hours
if [ "$RC" -ne 0 ]; then ok 'CPU-hours helper fails on malformed cluster core line without reusing stale n_cores'; else not_ok 'CPU-hours helper fails on malformed cluster core line without reusing stale n_cores' 'expected non-zero status'; fi
assert_contains "$STDERR" 'Unable to read the number of cores' 'CPU-hours helper reports unreadable core count'
assert_not_contains "$OUT" 'Cluster = cluster-b' 'CPU-hours helper does not reuse prior cluster n_cores for cluster-b'

run perl "$CPU_HELPER" -M 'localcluster;id' -i day -t hours
if [ "$RC" -ne 0 ]; then ok 'CPU-hours helper rejects command injection on -M'; else not_ok 'CPU-hours helper rejects command injection on -M' 'expected non-zero status'; fi
assert_contains "$STDERR" 'invalid cluster name' 'CPU-hours helper reports invalid cluster name'

run perl "$CPU_HELPER" -M localcluster -p 'debug;id' -i day -t hours
if [ "$RC" -ne 0 ]; then ok 'CPU-hours helper rejects command injection on -p'; else not_ok 'CPU-hours helper rejects command injection on -p' 'expected non-zero status'; fi
assert_contains "$STDERR" 'invalid partition' 'CPU-hours helper reports invalid partition'

printf '1..%d\n' "$TESTS"
if [ "$FAILURES" -ne 0 ]; then
    printf '# %d of %d assertions failed\n' "$FAILURES" "$TESTS" >&2
    exit 1
fi
printf '# all %d assertions passed\n' "$TESTS"
