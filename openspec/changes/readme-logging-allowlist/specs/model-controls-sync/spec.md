# Spec Delta

## MODIFIED Requirements

### Requirement: Bound write volume and fail closed
The worker SHALL write at most `max_writes_per_run` (default 25) model records per pass, SHALL abort and report unexpected mass changes (especially disappearing options), and SHALL write in dry-run mode nothing. In apply mode it SHALL write only to models in `apply_allowlist` when that list is non-empty, and SHALL allow all mapped models on configured connections when `apply_allowlist` is empty. The `apply_all_mapped_models` configuration key SHALL NOT exist.

#### Scenario: Dry run on an empty volume
- **WHEN** the worker runs with `SYNC_MODE=dry-run` and an empty SQLite volume
- **THEN** it logs the planned changes for eligible models, makes no `POST` request to Open WebUI, creates no ownership rows, and exits successfully when the run is healthy

#### Scenario: Empty allowlist in apply mode
- **WHEN** `SYNC_MODE=apply` and `apply_allowlist` is empty
- **THEN** all mapped models on configured connections are eligible for writes (bounded by `max_writes_per_run` and the mass-change guard), and no fail-closed configuration error is raised

#### Scenario: All mapped models policy
- **WHEN** `SYNC_MODE=apply`, `apply_allowlist` is empty and a new model appears on one of the configured connections
- **THEN** the new model is eligible for enrollment without adding it to `apply_allowlist`

#### Scenario: Non-empty allowlist in apply mode
- **WHEN** `SYNC_MODE=apply` and `apply_allowlist` contains only `ds.deepseek-flash`
- **THEN** `ds.deepseek-flash` is written when planned and every other mapped model is skipped with reason `not in apply_allowlist`

#### Scenario: Write cap exceeded
- **WHEN** the number of planned writes exceeds `max_writes_per_run`
- **THEN** the worker writes at most the configured cap, reports the remaining models as skipped, and does not exceed the cap

#### Scenario: Unexpected mass removal
- **WHEN** a large fraction of previously owned options would disappear in one pass
- **THEN** the worker aborts writes for those models and reports the suspected mass change
