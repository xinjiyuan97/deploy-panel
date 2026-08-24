-- Panel schema. Applied in full on every start; every statement is idempotent.

CREATE TABLE IF NOT EXISTS users (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    username      TEXT    NOT NULL UNIQUE,
    password_hash TEXT    NOT NULL,
    role          TEXT    NOT NULL DEFAULT 'admin',
    disabled      INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT    NOT NULL,
    last_login_at TEXT
);

CREATE TABLE IF NOT EXISTS sessions (
    id         TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token TEXT    NOT NULL,
    created_at TEXT    NOT NULL,
    expires_at TEXT    NOT NULL,
    ip         TEXT    NOT NULL DEFAULT '',
    user_agent TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Per-user TOTP state lives outside users so existing installations can pick
-- the feature up without a fragile ALTER TABLE migration. A row may exist
-- while setup is pending; enabled remains 0 until the first code is verified.
CREATE TABLE IF NOT EXISTS user_totp (
    user_id     INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    secret      TEXT    NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 0,
    confirmed_at TEXT,
    updated_at  TEXT    NOT NULL
);

-- Quick installs run asynchronously. Keeping the job and its bounded output in
-- SQLite means the result remains visible after a browser refresh or restart.
CREATE TABLE IF NOT EXISTS install_jobs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id  TEXT    NOT NULL,
    package_name TEXT   NOT NULL,
    command     TEXT    NOT NULL,
    status      TEXT    NOT NULL,
    output      TEXT    NOT NULL DEFAULT '',
    exit_code   INTEGER,
    actor       TEXT    NOT NULL DEFAULT '',
    started_at  TEXT,
    finished_at TEXT,
    created_at  TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_install_jobs_package ON install_jobs(package_id, id DESC);

-- An "app" is one deployable binary fronted by one nginx upstream. It always has
-- two slots (blue/green) on two fixed ports; a release is deployed into the idle
-- slot and traffic is shifted by rewriting upstream weights.
CREATE TABLE IF NOT EXISTS apps (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL UNIQUE,
    description    TEXT    NOT NULL DEFAULT '',
    exec_args      TEXT    NOT NULL DEFAULT '',   -- appended after the binary path
    env            TEXT    NOT NULL DEFAULT '',   -- KEY=VALUE per line
    workdir        TEXT    NOT NULL DEFAULT '',
    port_env       TEXT    NOT NULL DEFAULT 'PORT',
    health_path    TEXT    NOT NULL DEFAULT '',   -- empty disables health gating
    blue_port      INTEGER NOT NULL,
    green_port     INTEGER NOT NULL,
    active_slot    TEXT    NOT NULL DEFAULT 'blue',
    canary_weight  INTEGER NOT NULL DEFAULT 0,    -- % of traffic on the idle slot
    canary_header  TEXT    NOT NULL DEFAULT '',   -- e.g. X-Canary: always route to idle slot
    upstream_name  TEXT    NOT NULL,
    domain         TEXT    NOT NULL DEFAULT '',
    manage_nginx   INTEGER NOT NULL DEFAULT 1,
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS releases (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id      INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    version     TEXT    NOT NULL,
    filename    TEXT    NOT NULL,
    path        TEXT    NOT NULL,
    sha256      TEXT    NOT NULL,
    size        INTEGER NOT NULL,
    notes       TEXT    NOT NULL DEFAULT '',
    uploaded_by TEXT    NOT NULL DEFAULT '',
    created_at  TEXT    NOT NULL,
    UNIQUE(app_id, version)
);
CREATE INDEX IF NOT EXISTS idx_releases_app ON releases(app_id);

-- Which release is currently installed in each slot.
CREATE TABLE IF NOT EXISTS slot_state (
    app_id     INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    slot       TEXT    NOT NULL,
    release_id INTEGER REFERENCES releases(id) ON DELETE SET NULL,
    updated_at TEXT    NOT NULL,
    PRIMARY KEY (app_id, slot)
);

CREATE TABLE IF NOT EXISTS deployments (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id      INTEGER NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    release_id  INTEGER REFERENCES releases(id) ON DELETE SET NULL,
    slot        TEXT    NOT NULL,
    status      TEXT    NOT NULL,  -- running | success | failed
    log         TEXT    NOT NULL DEFAULT '',
    actor       TEXT    NOT NULL DEFAULT '',
    started_at  TEXT    NOT NULL,
    finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_deployments_app ON deployments(app_id, id DESC);

CREATE TABLE IF NOT EXISTS cron_jobs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT    NOT NULL UNIQUE,
    schedule    TEXT    NOT NULL,
    command     TEXT    NOT NULL,
    workdir     TEXT    NOT NULL DEFAULT '',
    env         TEXT    NOT NULL DEFAULT '',
    timeout_sec INTEGER NOT NULL DEFAULT 300,
    enabled     INTEGER NOT NULL DEFAULT 1,
    created_at  TEXT    NOT NULL,
    updated_at  TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS cron_runs (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id      INTEGER NOT NULL REFERENCES cron_jobs(id) ON DELETE CASCADE,
    status      TEXT    NOT NULL,  -- running | success | failed | timeout
    exit_code   INTEGER NOT NULL DEFAULT 0,
    output      TEXT    NOT NULL DEFAULT '',
    trigger     TEXT    NOT NULL DEFAULT 'schedule',
    started_at  TEXT    NOT NULL,
    finished_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_cron_runs_job ON cron_runs(job_id, id DESC);

CREATE TABLE IF NOT EXISTS nginx_backups (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    path       TEXT    NOT NULL,
    content    TEXT    NOT NULL,
    actor      TEXT    NOT NULL DEFAULT '',
    note       TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_nginx_backups_path ON nginx_backups(path, id DESC);

CREATE TABLE IF NOT EXISTS audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    actor      TEXT    NOT NULL DEFAULT '',
    action     TEXT    NOT NULL,
    target     TEXT    NOT NULL DEFAULT '',
    detail     TEXT    NOT NULL DEFAULT '',
    ok         INTEGER NOT NULL DEFAULT 1,
    ip         TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_created ON audit_log(id DESC);

CREATE TABLE IF NOT EXISTS agent_conversations (
    id         TEXT PRIMARY KEY,
    title      TEXT NOT NULL DEFAULT '',
    agent_id   TEXT NOT NULL DEFAULT 'ops',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
    role            TEXT NOT NULL,
    parts           TEXT NOT NULL,  -- JSON array of MessagePart
    created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agent_messages_conv ON agent_messages(conversation_id, id);
