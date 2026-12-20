# slurm-bank

Slurm resource-banking domain for allocating, tracking, auditing, and enforcing consumable compute budgets across clusters, accounts, and users.

## Language

### Topology & Identity

**Cluster**:
A distinct Slurm scheduler deployment and accounting domain identified by a single name.
_Avoid_: Site, environment, host group

**Account**:
A hierarchical Slurm accounting entity (also exposed as a **Project**) that holds **Allocations**, policy limits, coordinators, and **User** **Associations**.
_Avoid_: Group, team, tenant, fund

**User**:
An individual Slurm account holder who submits jobs and belongs to one or more **Accounts** via **Associations**.
_Avoid_: Member, owner, operator

**Association**:
The binding of a **Cluster**, **Account**, optional **User**, and optional partition where Slurm stores and enforces **Allocations** and policy limits.
_Avoid_: Membership, link, grant row

**HostInfo**:
The ambient identity source distinguishing the OS-authenticated **Actor** recorded in the **Audit Ledger**, the caller **Username** used for user-scoped queries, and the local hostname.
_Avoid_: Current user, env user

**Clock**:
The authoritative time source used for **Audit Ledger** timestamps and default historical reporting windows.
_Avoid_: System time, wall clock

### Resources & Balances

**TRES**:
A Trackable Resource tracked and budgeted by Slurm accounting: `cpu`, `billing`, `node`, generic or typed GPU (`gres/gpu`, `gres/gpu:<model>`), or `license/<name>`. Memory (`mem`) is excluded from banking.
_Avoid_: Metric, quota type, unit

**Allocation**:
The finite ceiling of consumable **TRES** minutes configured on an **Account**'s **Association** in Slurm; also called a **Limit**. An unset value means unlimited and is distinct from zero.
_Avoid_: Quota, budget, credit cap

**Usage**:
Historical **TRES** minutes already consumed by completed or running work under an **Account** or **User**.
_Avoid_: Spend, burn, raw seconds

**Running Commitment**:
**TRES** minutes currently reserved by in-flight running jobs against an **Account**'s **Allocation**.
_Avoid_: Pending hold, in-flight usage, locked hours

**Balance**:
The remaining **TRES** budget derived from an **Account**'s **Allocation** minus **Usage**. Reported in whole hours as **Available** (`Allocation - Usage`), **Effective Available** (`Allocation - Usage - Running Commitment`), or **Withdrawable** (the non-negative portion safely removable after subtracting **Usage**, **Running Commitment**, and truncation margin).
_Avoid_: Credit left, net hours, remaining quota

### Accounting Operations

**Deposit**:
An atomic, locked operation that adds whole hours of a **TRES** to an **Account**'s **Allocation** and records the change in the **Audit Ledger**. Zero-hour deposits are no-ops.
_Avoid_: Credit, top-up, grant add

**Deduct**:
An atomic, locked operation that removes whole hours of a **TRES** from an **Account**'s **Allocation**, refusing to withdraw below **Usage** and **Running Commitment** for non-CPU **TRES**.
_Avoid_: Debit, clawback, charge

**Transfer**:
An atomic dual-account operation moving whole hours of a **TRES** from a source **Account** to a distinct destination **Account** under deterministic lock order, rolling back the debit only if the credit did not commit.
_Avoid_: Move, reallocate, reassign

**Refund**:
A **Deposit** of a completed job's consumed **TRES** hours back to an **Account**, deduplicated against the **Audit Ledger** unless explicitly forced.
_Avoid_: Reversal, credit-back, undo

**Expire**:
An atomic, locked operation that resets an **Account**'s CPU, specified **TRES**, or all tracked **TRES** **Allocations** to zero while recording each zeroed resource in the **Audit Ledger**.
_Avoid_: Close, purge, delete balance

**Suspend**:
An atomic, locked operation that blocks new job submissions on an **Account** without clearing its **Allocation** or **Balance**. **Resume** removes that submission hold.
_Avoid_: Freeze, disable, lock account

### Safety, Audit & Estimation

**Enforcement Preconditions**:
The live **Cluster** requirements checked before non-CPU **TRES** mutations: multifactor priority enabled, the target **TRES** tracked, limit enforcement active, non-root **Account**, and agreement between database and controller limits.
_Avoid_: Preflight checks, cluster readiness

**Account Lock**:
An exclusive advisory lock keyed by case-folded **Cluster** and **Account** that serializes concurrent banking mutations for that pair (or sorted pairs during a **Transfer**).
_Avoid_: Mutex, table lock, file semaphore

**Audit Ledger**:
An append-only chronological record of banking mutations capturing timestamp, operation, **Actor**, host, **Cluster**, **Account**, **TRES**, delta hours, before/after minutes, optional job ID, reason, and forced flag.
_Avoid_: Event log, journal, history file

**Job Script**:
A batch submission file whose header directives define walltime, node/task/CPU layout, GPU requests, partition, and **Account** for pre-submission **TRES** estimation and **Balance** checks.
_Avoid_: Sbatch file, payload, template
