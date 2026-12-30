-- Least-privilege grants for the ingestion/query runtime login. {{role}} is replaced by the
-- operator (psql -v or sed) with an existing non-owner, non-superuser role. The runtime may publish
-- (replace rows and advance the state row) but never run DDL or delete namespaces.
GRANT SELECT, UPDATE (revision, data_revision, evaluated_at, schema_version)
    ON cao_canonical_state TO {{role}};
GRANT SELECT, INSERT, DELETE ON cao_canonical_repositories TO {{role}};
GRANT SELECT, INSERT, DELETE ON cao_canonical_workflows TO {{role}};
GRANT SELECT, INSERT, DELETE ON cao_canonical_runs TO {{role}};
