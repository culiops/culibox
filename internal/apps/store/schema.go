package store

// schemaVersion is the PRAGMA user_version this code writes. A file with a
// higher one was written by a newer CuliBox and is opened read-only.
const schemaVersion = 1

// schemaV1 is the whole of apps.db at version 1. Times are unix seconds. The
// JSON columns hold JSON text the store does not interpret.
//
// There is deliberately no problems table and no run-now log (ruling R12):
// need_reconfirm, migration_failed and budget_ceiling live in instances.paused,
// the rest are derived when a card is read, a skipped schedule slot is a runs
// row (state 'skipped'), and run-now counts come from runs (RunsToday).
//
// runs_one_running is the claim of InsertRun: at most one running run per
// instance (spec §8 layer 6), enforced by the database so two writers cannot
// both pass a check-then-insert.
const schemaV1 = `
CREATE TABLE instances (
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  app TEXT NOT NULL,
  version TEXT NOT NULL,
  state_version TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL,
  paused TEXT NOT NULL DEFAULT '',            -- '' | need_reconfirm | migration_failed | budget_ceiling
  pause_reason TEXT NOT NULL DEFAULT '',
  confirmed_needs TEXT NOT NULL,
  needs_hash TEXT NOT NULL,
  params TEXT NOT NULL DEFAULT '{}',
  picks TEXT NOT NULL DEFAULT '{}',           -- source -> connection name
  sources_on TEXT NOT NULL DEFAULT '[]',
  acks TEXT NOT NULL DEFAULT '{}',            -- connection -> accepted full-access acknowledgement digest
  schedule_hhmm TEXT NOT NULL,
  ceiling_override TEXT NOT NULL DEFAULT '{}',
  quiet_slot INTEGER NOT NULL DEFAULT 0,      -- latest schedule slot that passed with no row (turned off, not approved)
  approved_hash TEXT NOT NULL DEFAULT '',     -- the needs hash the person approved a trial under; '' = in trial (E5)
  approved_trial_run TEXT,                    -- the trial run that approval was given on; NULL = none
  created_at INTEGER NOT NULL,
  UNIQUE(project, app)
);
CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  trigger TEXT NOT NULL,                      -- schedule | now | catch_up | trial
  slot INTEGER,
  state TEXT NOT NULL,                        -- running | succeeded | failed | skipped | ...
  class TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  app_version TEXT NOT NULL,
  prompt_versions TEXT NOT NULL DEFAULT '{}',
  model TEXT NOT NULL DEFAULT '',
  agent_retries INTEGER NOT NULL DEFAULT 0,
  check_result TEXT NOT NULL DEFAULT '',
  cost_usd REAL NOT NULL DEFAULT 0,
  paid_requests TEXT NOT NULL DEFAULT '{}',
  tunnels TEXT NOT NULL DEFAULT '{}',
  needs_hash TEXT NOT NULL DEFAULT '',        -- the instance's confirmed needs hash the run started under
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  ended_at INTEGER,
  kept INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE steps (
  run_id TEXT NOT NULL,
  step TEXT NOT NULL,
  attempt INTEGER NOT NULL,
  state TEXT NOT NULL,
  class TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  agent_session_id TEXT NOT NULL DEFAULT '',
  cost_usd REAL NOT NULL DEFAULT 0,
  paid_requests INTEGER NOT NULL DEFAULT 0,
  narrowed INTEGER NOT NULL DEFAULT 1,        -- 1: AWS credentials narrowed by an Allow-list policy; 0: sso_direct, not narrowable
  paid_caps TEXT NOT NULL DEFAULT '',         -- JSON PaidCaps the step started with; '' = no paid source, or settled (R14)
  principal TEXT NOT NULL DEFAULT '',         -- step-<hex>: its box's egress and broker principal, set before the box runs; '' = none
  started_at INTEGER,
  ended_at INTEGER,
  PRIMARY KEY(run_id, step, attempt)
);
CREATE TABLE ledger (
  instance_id TEXT NOT NULL,
  month TEXT NOT NULL,                        -- 2006-01
  source TEXT NOT NULL,
  requests INTEGER NOT NULL,
  usd REAL NOT NULL,
  trial INTEGER NOT NULL DEFAULT 0,           -- 1: charged by a trial run, which never uses up the backfill (E5)
  PRIMARY KEY(instance_id, month, source, trial)
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); -- store_id: random, made with the schema (Store.StoreID)
CREATE INDEX runs_by_instance ON runs(instance_id, created_at);
CREATE UNIQUE INDEX runs_one_running ON runs(instance_id) WHERE state = 'running';
`

// schemaFeedback is the feedback table (apps phase 2): the person's one current
// answer per finding of an instance. It is NOT part of schemaV1 and the
// version stays 1: a CuliBox that only knows phase 1 still opens the file
// read-write (a bumped version would open it read-only). Open applies it on
// every writable open, so a phase 1 apps.db gains the table and a fresh one
// gets it right after schemaV1; checkColumns covers it like the rest. It is
// never applied to a file a newer CuliBox made (openNewer writes nothing).
// at is UTC, second precision, fixed width ("2006-01-02T15:04:05Z"), so the
// text sorts as time.
const schemaFeedback = `
CREATE TABLE IF NOT EXISTS feedback (
  instance_id TEXT NOT NULL,
  finding_id TEXT NOT NULL,
  grp TEXT NOT NULL,
  answer TEXT NOT NULL,
  actor TEXT NOT NULL,
  run_id TEXT NOT NULL,
  at TEXT NOT NULL,
  PRIMARY KEY(instance_id, finding_id)
);
`

// schemaRequests is the permission_requests table: what each app (reusable) or
// each single change (single_use) was allowed, by whom and until when. It is
// kept beside instances.approved_hash, and a run needs both to agree. Like
// schemaFeedback it is no part of schemaV1 and the version stays 1, so an
// earlier CuliBox still opens the file and works by approved_hash alone.
// Times are unix seconds, 0 = none; power and bound_to are JSON.
//
// extra is a JSON object for fields to come: checkColumns refuses a file that
// lacks a column, so a column added later would lock out every store there is.
//
// The unique index is the promise of one live record per app: the claim and
// every write that replaces a record rely on it. The one of the open write
// requests keeps every other write of the store cheap: each asks for them.
const schemaRequests = `
CREATE TABLE IF NOT EXISTS permission_requests (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  project TEXT NOT NULL,
  app TEXT NOT NULL,
  mode TEXT NOT NULL,                         -- reusable | single_use
  state TEXT NOT NULL,                        -- trial | waiting | approved | used | void | ended | stopped | refused
  term TEXT NOT NULL,                         -- 90d | until_stopped
  needs_hash TEXT NOT NULL,                   -- the needs the person was shown
  trial_run TEXT NOT NULL,                    -- the trial run the approval rests on
  power TEXT NOT NULL,
  bound_to TEXT NOT NULL,                     -- '' = nothing (reusable)
  task TEXT NOT NULL,
  reason TEXT NOT NULL,
  approved_by TEXT NOT NULL,
  approved_where TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  approved_at INTEGER NOT NULL,
  starts_at INTEGER NOT NULL,
  ends_at INTEGER NOT NULL,
  used_at INTEGER NOT NULL,
  extra TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS permission_requests_by_instance ON permission_requests(instance_id);
CREATE UNIQUE INDEX IF NOT EXISTS permission_requests_one_live ON permission_requests(instance_id)
  WHERE mode = 'reusable' AND state IN ('trial', 'approved');
CREATE INDEX IF NOT EXISTS permission_requests_open_writes ON permission_requests(instance_id)
  WHERE mode = 'single_use' AND state IN ('waiting', 'approved');
`

// schemaTold is what an app that speaks only when something needs the person
// (notify: needs_you) has told: one row per finding of an instance, with the
// run that noted it. Like schemaFeedback it is no part of schemaV1 and the
// version stays 1. seen_at is unix seconds.
const schemaTold = `
CREATE TABLE IF NOT EXISTS told_findings (
  instance_id TEXT NOT NULL,
  finding_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  seen_at INTEGER NOT NULL,
  PRIMARY KEY(instance_id, finding_id)
);
CREATE INDEX IF NOT EXISTS told_findings_by_run ON told_findings(run_id);
`

// schemaSkillChanges is the writes CuliBox made to a skill on the person's click
// (skillchanges.go). Like schemaFeedback it is no part of schemaV1 and the version
// stays 1. at and undone_at are unix seconds, 0 = not undone. before_text is the
// old file, whole and byte for byte. Rows are read in the order they were written
// (rowid): the clock can give two the same second. undoing marks the one change of
// an instance whose Undo was about to write and is not noted yet.
const schemaSkillChanges = `
CREATE TABLE IF NOT EXISTS skill_changes (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  finding_id TEXT NOT NULL,
  grp TEXT NOT NULL,
  skill TEXT NOT NULL,
  whose TEXT NOT NULL,                        -- project | person
  place TEXT NOT NULL,
  path_sha TEXT NOT NULL,                     -- SHA-256 of the written file's path, never the path
  before_sha TEXT NOT NULL,
  after_sha TEXT NOT NULL,
  actor TEXT NOT NULL,
  before_text BLOB NOT NULL,
  at INTEGER NOT NULL,
  undone_at INTEGER NOT NULL DEFAULT 0,
  undoing INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS skill_changes_by_instance ON skill_changes(instance_id);
`
