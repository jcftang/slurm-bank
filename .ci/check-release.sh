#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
release_version=$(cat VERSION)
version=$(sed 's/^slurm-bank-//' VERSION)
go_version=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' internal/cli/cli.go)
rpm_version=$(awk '/^Version:/ { print $2 }' slurm-bank.spec)
test "$version" = "$go_version"
test "$version" = "$rpm_version"
if tag=$(git describe --exact-match --tags --match 'slurm-bank-*' HEAD 2>/dev/null); then
    test "$tag" = "$release_version"
fi
make build
for page in *.1; do
    test -s "$page"
    groff -Tutf8 -man "$page" > /dev/null
done
mkdir -p artifacts
# Unlike make dist, this does not depend on a remote html branch.
git archive --format=tar --prefix="slurm-bank-$version/" HEAD | gzip > "artifacts/slurm-bank-$version.tar.gz"
archive=$(mktemp -d)
trap 'rm -rf "$archive"' EXIT
tar -xzf "artifacts/slurm-bank-$version.tar.gz" -C "$archive"
test -f "$archive/slurm-bank-$version/slurm-bank.spec"
test -f "$archive/slurm-bank-$version/go.mod"
test -f "$archive/slurm-bank-$version/cmd/sbank/main.go"
make -C "$archive/slurm-bank-$version" build
