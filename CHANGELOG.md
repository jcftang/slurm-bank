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
- Fix bare long boolean flags (`--setdefault`) to always set `true` while preserving `--no<flag>` and short-flag toggle semantics.
- Prevent `Slurm.account_limits` from overwriting numeric account limits with trailing empty or non-numeric partition rows.
- Switch `mins_to_hrs`, `round_float_str`, `secs_to_mins_rounded`, and `round_secs_to_hours` to overflow-safe IEEE round-half-to-even with direct `i64` parsing and float range guards, and expand `is_unicode_space_char` to all 25 Unicode `White_Space` code points.
- Ignore `#SBATCH -N` node ranges when `-n` is specified in `estimate_script_cpu`.
- Propagate exact `sbatch` exit codes in `sbank submit` without appending `error: exit status N`.
- Expose `-p`/`--partition`, `-i`/`--interval`, and `-t`/`--time` options on `sbank cluster cpuhrs` while preserving default output.
- Resolve real invoking UID (`getuid()`) in `sbank_current_username`, use local timezone (`std.time.local`) for default `sreport` end date, and retry `EINTR` / preserve non-contention `flock()` `errno` in `c/posix_helpers.c` and `sbank/lock.blood`.
- Remove obsolete `WVPASS which perl` check from `t/test.sh` and expand native Blood unit tests.
