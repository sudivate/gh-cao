-- Java-owned canonical storage subset (repositories, workflows, runs). Table names differ from the
-- Go server's physical schema (server/internal/postgresx/schema.sql) because the layouts are NOT
-- interchangeable: no daily Run partitioning and a reduced column set. Run only by the schema
-- owner through CanonicalBootstrap; runtime processes never execute DDL. Per
-- specs/dashboard-data.md section 5.2 there is no JSON/JSONB column: every value is a native SQL
-- scalar, and present_fields keeps an absent field distinct from an explicit null (section 15.1).
CREATE TABLE IF NOT EXISTS cao_canonical_state (
    namespace TEXT PRIMARY KEY CHECK (namespace <> ''),
    layout INTEGER NOT NULL DEFAULT 1 CHECK (layout = 1),
    revision BIGINT NOT NULL DEFAULT 0 CHECK (revision >= 0),
    data_revision TEXT NOT NULL DEFAULT '',
    evaluated_at TIMESTAMPTZ,
    schema_version BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS cao_canonical_repositories (
    namespace TEXT NOT NULL REFERENCES cao_canonical_state(namespace) ON DELETE CASCADE,
    ordinal BIGINT NOT NULL CHECK (ordinal >= 0),
    present_fields BIT VARYING NOT NULL CHECK (bit_length(present_fields) = 7),
    id TEXT NOT NULL CHECK (id <> ''),
    name TEXT,
    observed_at TIMESTAMPTZ,
    owner TEXT,
    rollout_mode TEXT,
    lifecycle TEXT,
    visibility TEXT,
    PRIMARY KEY (namespace, id),
    UNIQUE (namespace, ordinal)
);

CREATE TABLE IF NOT EXISTS cao_canonical_workflows (
    namespace TEXT NOT NULL REFERENCES cao_canonical_state(namespace) ON DELETE CASCADE,
    ordinal BIGINT NOT NULL CHECK (ordinal >= 0),
    present_fields BIT VARYING NOT NULL CHECK (bit_length(present_fields) = 9),
    id TEXT NOT NULL CHECK (id <> ''),
    name TEXT,
    path TEXT,
    state TEXT,
    created_at TIMESTAMPTZ,
    observed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ,
    repository_id TEXT NOT NULL CHECK (repository_id <> ''),
    source_kind TEXT,
    PRIMARY KEY (namespace, id),
    UNIQUE (namespace, ordinal),
    FOREIGN KEY (namespace, repository_id) REFERENCES cao_canonical_repositories(namespace, id)
        DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS cao_canonical_workflows_repository
    ON cao_canonical_workflows (namespace, repository_id, ordinal);

CREATE TABLE IF NOT EXISTS cao_canonical_runs (
    namespace TEXT NOT NULL REFERENCES cao_canonical_state(namespace) ON DELETE CASCADE,
    ordinal BIGINT NOT NULL CHECK (ordinal >= 0),
    present_fields BIT VARYING NOT NULL CHECK (bit_length(present_fields) = 14),
    id TEXT NOT NULL CHECK (id <> ''),
    repository_id TEXT NOT NULL CHECK (repository_id <> ''),
    workflow_id TEXT NOT NULL CHECK (workflow_id <> ''),
    github_run_id TEXT,
    attempt BIGINT CHECK (attempt >= 1),
    event TEXT,
    status TEXT,
    conclusion TEXT,
    created_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ,
    head_sha TEXT,
    model_id TEXT,
    run_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (namespace, id),
    UNIQUE (namespace, ordinal),
    FOREIGN KEY (namespace, repository_id) REFERENCES cao_canonical_repositories(namespace, id)
        DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (namespace, workflow_id) REFERENCES cao_canonical_workflows(namespace, id)
        DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS cao_canonical_runs_repository
    ON cao_canonical_runs (namespace, repository_id, ordinal);
CREATE INDEX IF NOT EXISTS cao_canonical_runs_workflow
    ON cao_canonical_runs (namespace, workflow_id, ordinal);
