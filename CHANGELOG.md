# Changelog

## Unreleased (`rewrite/blood`)

- Rewrite `slurm-bank` (`sbank`) from Go to Blood (`v0.0.29`) with a minimal portable C POSIX shim (`c/posix_helpers.c`) for advisory `flock`, append-locked audit writes, `gethostname`, `getpwuid`, and executable lookup.
- Preserve full CLI, Slurm CLI adapter, POSIX `cksum` lock-file, JSONL audit-log, and text/JSON/CSV output compatibility across all 12 subcommands (`version`, `time`, `deposit`, `deduct`, `transfer`, `audit`, `balance`, `cluster`, `project`, `user`, `submit`, `refund`).
- Use Blood `service`/`layer` seams (`HostInfo`, `Locker`, `AuditLedger`, `Slurm`, `CommandRunner`, `DebugLog`, `Output`).
- Fix `cluster_capacity` multiplication overflow by using `safe_mul`.
- Fix billing-weight `ceil(total)` float-to-int64 overflow by checking upper bounds before conversion instead of clamping overflow to `1`.
- Make `#SBATCH` directive parsing quote-aware so quoted values containing spaces/flags (e.g. `--comment="foo -N 4"`) are not misparsed as directives.
- Reuse unified TRES and numeric parsers (`parse_tres_map`, `parse_billing_weights`, `parse_uint`, `round_float_str`) in `Slurm.Exec` instead of duplicating parsers.
- Add native Blood test suites covering validation, TRES, time/`#SBATCH`, locking/audit JSONL, and CLI flags/formatting.
- Update `Makefile`, `bump-version`, `.ci/check-release.sh`, `.ci/check-source.sh`, `.github/workflows/functional-tests.yml` (adding `test-account-mgmt.sh`), `.github/workflows/package.yml`, and `slurm-bank.spec` for Blood builds.
