CREATE TABLE cli_journals (
    id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    plan_json TEXT NOT NULL,
    report_json TEXT NOT NULL,
    created_at TEXT NOT NULL
);

CREATE INDEX idx_cli_journals_created ON cli_journals(created_at DESC);

CREATE TABLE cli_publish_jobs (
    id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL,
    mode TEXT NOT NULL,
    status TEXT NOT NULL,
    result_json TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_cli_publish_jobs_updated ON cli_publish_jobs(updated_at DESC);

CREATE TABLE cli_kv (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
