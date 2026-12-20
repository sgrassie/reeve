package store

const schemaV1 = `
CREATE TABLE IF NOT EXISTS projects (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL,
    root_path            TEXT NOT NULL UNIQUE,
    default_branch       TEXT NOT NULL,
    default_orchestrator TEXT NOT NULL,
    created_at           TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS workspaces (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    path        TEXT NOT NULL UNIQUE,
    branch      TEXT NOT NULL,
    base_commit TEXT NOT NULL,
    is_main     INTEGER NOT NULL DEFAULT 0,
    lock_run_id TEXT,
    status      TEXT NOT NULL,
    created_at  TEXT NOT NULL,
    UNIQUE(project_id, name)
);

CREATE TABLE IF NOT EXISTS checkpoints (
    id           TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    run_id       TEXT,
    git_ref      TEXT NOT NULL,
    commit_sha   TEXT NOT NULL,
    diff_stat    TEXT NOT NULL,
    summary      TEXT NOT NULL,
    created_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id                  TEXT PRIMARY KEY,
    project_id          TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title               TEXT NOT NULL,
    orchestrator_agent  TEXT NOT NULL,
    orchestrator_model  TEXT NOT NULL DEFAULT '',
    orchestrator_ext_id TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
    id            TEXT PRIMARY KEY,
    session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    workspace_id  TEXT NOT NULL REFERENCES workspaces(id),
    parent_run_id TEXT,
    agent_id      TEXT NOT NULL,
    model         TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL,
    safety_tier   TEXT NOT NULL,
    external_id   TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL,
    prompt        TEXT NOT NULL,
    final_output  TEXT NOT NULL DEFAULT '',
    error_text    TEXT NOT NULL DEFAULT '',
    started_at    TEXT NOT NULL,
    ended_at      TEXT
);

CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id, started_at);
CREATE INDEX IF NOT EXISTS idx_runs_workspace ON runs(workspace_id, started_at);

CREATE TABLE IF NOT EXISTS run_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id       TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL,
    kind         TEXT NOT NULL,
    payload_json TEXT NOT NULL,
    created_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_run_events_run_seq ON run_events(run_id, seq);

CREATE TABLE IF NOT EXISTS memory_entries (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    workspace_id TEXT,
    topic_key    TEXT NOT NULL,
    kind         TEXT NOT NULL,
    status       TEXT NOT NULL,
    content      TEXT NOT NULL,
    tags_json    TEXT NOT NULL DEFAULT '[]',
    author_agent TEXT NOT NULL,
    run_id       TEXT,
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_project_status ON memory_entries(project_id, status, updated_at);
CREATE INDEX IF NOT EXISTS idx_memory_project_topic ON memory_entries(project_id, topic_key);

CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
    topic_key,
    content,
    tags_json,
    content='memory_entries',
    content_rowid='rowid'
);

CREATE TRIGGER IF NOT EXISTS memory_entries_ai AFTER INSERT ON memory_entries BEGIN
    INSERT INTO memory_fts(rowid, topic_key, content, tags_json)
    VALUES (new.rowid, new.topic_key, new.content, new.tags_json);
END;

CREATE TRIGGER IF NOT EXISTS memory_entries_ad AFTER DELETE ON memory_entries BEGIN
    INSERT INTO memory_fts(memory_fts, rowid, topic_key, content, tags_json)
    VALUES ('delete', old.rowid, old.topic_key, old.content, old.tags_json);
END;

CREATE TRIGGER IF NOT EXISTS memory_entries_au AFTER UPDATE ON memory_entries BEGIN
    INSERT INTO memory_fts(memory_fts, rowid, topic_key, content, tags_json)
    VALUES ('delete', old.rowid, old.topic_key, old.content, old.tags_json);
    INSERT INTO memory_fts(rowid, topic_key, content, tags_json)
    VALUES (new.rowid, new.topic_key, new.content, new.tags_json);
END;

CREATE TABLE IF NOT EXISTS quota_pools (
    id            TEXT PRIMARY KEY,
    display_name  TEXT NOT NULL,
    provider      TEXT NOT NULL,
    plan_type     TEXT NOT NULL,
    soft_limit_5h INTEGER NOT NULL DEFAULT 0,
    soft_limit_7d INTEGER NOT NULL DEFAULT 0,
    config_json   TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS usage_events (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    pool_id            TEXT NOT NULL REFERENCES quota_pools(id),
    agent_id           TEXT NOT NULL,
    model              TEXT NOT NULL DEFAULT '',
    project_id         TEXT,
    run_id             TEXT,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    thinking_tokens    INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    duration_ms        INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_usage_pool_time ON usage_events(pool_id, created_at);

CREATE TABLE IF NOT EXISTS quota_snapshots (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    pool_id         TEXT NOT NULL REFERENCES quota_pools(id),
    window_kind     TEXT NOT NULL,
    utilization_pct REAL,
    resets_at       TEXT,
    source          TEXT NOT NULL,
    raw_meta_json   TEXT NOT NULL DEFAULT '{}',
    observed_at     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_quota_snapshots_pool ON quota_snapshots(pool_id, window_kind, observed_at);

CREATE TABLE IF NOT EXISTS pending_merges (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    run_id       TEXT,
    strategy     TEXT NOT NULL,
    status       TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    resolved_at  TEXT
);
`

const schemaV2 = `
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
`

const schemaV3 = `
CREATE TABLE IF NOT EXISTS run_processes (
    run_id     TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
    pid        INTEGER NOT NULL,
    started_at TEXT NOT NULL
);
`

const schemaV4 = `
CREATE INDEX IF NOT EXISTS idx_run_events_created ON run_events(created_at);
CREATE INDEX IF NOT EXISTS idx_usage_events_created ON usage_events(created_at);
CREATE INDEX IF NOT EXISTS idx_quota_snapshots_observed ON quota_snapshots(observed_at);
CREATE INDEX IF NOT EXISTS idx_sessions_project_updated ON sessions(project_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_checkpoints_workspace_created ON checkpoints(workspace_id, created_at);
CREATE INDEX IF NOT EXISTS idx_pending_merges_project_status ON pending_merges(project_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_pending_merges_workspace ON pending_merges(workspace_id);
CREATE INDEX IF NOT EXISTS idx_runs_session_ended ON runs(session_id, ended_at);
CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status);
`

const schemaV5 = `
ALTER TABLE runs ADD COLUMN escalated_at TEXT;
`

const schemaV6 = `
ALTER TABLE sessions ADD COLUMN resolved INTEGER NOT NULL DEFAULT 0;
`

const schemaV7 = `
CREATE TABLE IF NOT EXISTS decisions (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id),
    session_id   TEXT NOT NULL REFERENCES sessions(id),
    run_id       TEXT NOT NULL DEFAULT '',
    agent_id     TEXT NOT NULL DEFAULT '',
    role         TEXT NOT NULL,
    question     TEXT NOT NULL,
    options_json TEXT NOT NULL,
    recommended  INTEGER NOT NULL,
    reversible   INTEGER NOT NULL DEFAULT 0,
    status       TEXT NOT NULL,
    chosen       INTEGER,
    created_at   TEXT NOT NULL,
    answered_at  TEXT,
    delivered_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_decisions_session_status ON decisions(session_id, status);
CREATE INDEX IF NOT EXISTS idx_decisions_project_status ON decisions(project_id, status);
`

const schemaV8 = `
CREATE TABLE IF NOT EXISTS checklists (
    session_id TEXT PRIMARY KEY REFERENCES sessions(id),
    run_id     TEXT NOT NULL DEFAULT '',
    agent_id   TEXT NOT NULL DEFAULT '',
    title      TEXT NOT NULL DEFAULT '',
    steps_json TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
`

const schemaV9 = `
ALTER TABLE sessions ADD COLUMN parent_session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN fork_checkpoint_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN fork_workspace_id TEXT NOT NULL DEFAULT '';
`

const schemaV10 = `
CREATE TABLE IF NOT EXISTS project_instructions (
    project_id TEXT NOT NULL REFERENCES projects(id),
    version    INTEGER NOT NULL,
    body       TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (project_id, version)
);
`

const schemaV11 = `
ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_project_chat ON sessions(project_id) WHERE kind = 'project';
CREATE TABLE IF NOT EXISTS session_reports (
    id           TEXT PRIMARY KEY,
    project_id   TEXT NOT NULL REFERENCES projects(id),
    session_id   TEXT NOT NULL REFERENCES sessions(id),
    kind         TEXT NOT NULL,
    run_id       TEXT NOT NULL DEFAULT '',
    summary      TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    delivered_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_session_reports_project ON session_reports(project_id, created_at);
`

const schemaV12 = `
ALTER TABLE projects ADD COLUMN watch_prs INTEGER NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS pr_watches (
    id          TEXT PRIMARY KEY,
    project_id  TEXT NOT NULL REFERENCES projects(id),
    session_id  TEXT NOT NULL REFERENCES sessions(id),
    owner       TEXT NOT NULL,
    repo        TEXT NOT NULL,
    number      INTEGER NOT NULL,
    active      INTEGER NOT NULL DEFAULT 1,
    ready       INTEGER NOT NULL DEFAULT 0,
    state_json  TEXT NOT NULL DEFAULT '{}',
    last_error  TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    UNIQUE (session_id, owner, repo, number)
);
`

const schemaV13 = `
ALTER TABLE sessions ADD COLUMN snoozed_until TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN paused INTEGER NOT NULL DEFAULT 0;
`

const schemaV14 = `
CREATE TABLE project_outputs (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    size INTEGER NOT NULL,
    content_type TEXT NOT NULL,
    sha256 TEXT NOT NULL,
    session_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    agent_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (project_id, path)
);
`
