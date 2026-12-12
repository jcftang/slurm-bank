#!/usr/bin/env bash
set -euo pipefail
shopt -s nullglob
shopt -s globstar
cd "$(dirname "$0")/.."

go vet ./...
test -z "$(gofmt -l cmd internal)"

shell_files=(src/sbank.bash_completion t/*.sh .ci/**/*.sh wvtest.sh)
bash_files=()
for file in "${shell_files[@]}"; do
    bash -n "$file"
    bash_files+=("$file")
done
shellcheck --shell=bash --severity=error "${bash_files[@]}"
sh -n bump-version expiredb/expireprojects.sh
shellcheck --shell=sh --severity=error bump-version expiredb/expireprojects.sh
for file in mdwn2man wvtestrun; do
    if ! out=$(perl -cw "$file" 2>&1); then
        printf '%s\n' "$out" >&2
        exit 1
    fi
    printf '%s\n' "$out"
    if [[ "$out" != "$file syntax OK" ]]; then
        echo "Perl warnings detected in $file" >&2
        exit 1
    fi
done
