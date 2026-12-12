#!/usr/bin/env bash
set -Eeuo pipefail
trap 'printf "ERROR: %s:%s: %s (exit %s)\n" "${BASH_SOURCE[0]}" "$LINENO" "$BASH_COMMAND" "$?" >&2' ERR
cd "$(dirname "$0")/.."
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
mkdir -p "$top"/{BUILD,BUILDROOT,RPMS,SOURCES,SPECS,SRPMS}
version=$(cat VERSION)
git archive --format=tar --prefix="$version/" HEAD | gzip > "$top/SOURCES/$version.tar.gz"
rpmbuild -ba --without docs --define "_topdir $top" slurm-bank.spec
mapfile -t packages < <(find "$top/RPMS" -name '*.rpm')
test "${#packages[@]}" -eq 1
rpm -qp --requires "${packages[0]}" | tee "$top/rpm-requires.log"
grep -Eq '^slurm([[:space:]]|$)' "$top/rpm-requires.log"
mkdir -p artifacts
cp "${packages[@]}" "$top"/SRPMS/*.rpm artifacts/
# Minimal Rocky images can set tsflags=nodocs. Test the complete package,
# including its manual pages, rather than silently skipping documentation.
dnf --setopt=tsflags= install -y "${packages[0]}"
test -x /usr/bin/sbank
test -f /etc/bash_completion.d/sbank
# RPM build policy may compress installed manual pages.
test -s /usr/share/man/man1/sbank.1 ||
    test -s /usr/share/man/man1/sbank.1.gz
SBANK_BIN=/usr/bin/sbank bash t/functional.sh
SBANK_BIN=/usr/bin/sbank bash t/test-gpu-bank.sh
