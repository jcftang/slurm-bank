#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
make install DESTDIR="$stage" PREFIX=/usr
bin="$stage/usr/bin"
test -x "$bin/sbank"
test ! -e "$bin/shflags"
test ! -e "$bin/sbank-bank-common"
for page in sbank sbank-deposit sbank-deduct sbank-balance sbank-project sbank-user sbank-time sbank-cluster sbank-submit sbank-version sbank-refund; do
    test -s "$stage/usr/share/man/man1/$page.1"
done
expected=$(sed 's/^slurm-bank-//' VERSION)
test "$("$bin/sbank" version)" = "$expected"
SBANK_BIN="$bin/sbank" bash t/functional.sh
SBANK_BIN="$bin/sbank" bash t/test-gpu-bank.sh
SBANK_BIN="$bin/sbank" bash t/test-account-mgmt.sh
