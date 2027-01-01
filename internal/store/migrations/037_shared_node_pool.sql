-- Shared connection identities and private airport contributions.
-- The Go migration applies this schema and data backfill in one transaction.
CREATE TABLE IF NOT EXISTS shared_nodes (
    node_id TEXT PRIMARY KEY,
    connection_fingerprint TEXT NOT NULL,
    canonical_config TEXT NOT NULL UNIQUE,
    node_json TEXT NOT NULL,
    global_disabled INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_shared_nodes_fingerprint ON shared_nodes(connection_fingerprint);
CREATE TABLE IF NOT EXISTS airport_node_origins (
    airport_id INTEGER NOT NULL,
    node_id TEXT NOT NULL REFERENCES shared_nodes(node_id),
    original_name TEXT NOT NULL,
    original_region TEXT NOT NULL DEFAULT '',
    active INTEGER NOT NULL DEFAULT 1,
    revision INTEGER NOT NULL,
    last_seen TEXT NOT NULL,
    PRIMARY KEY (airport_id, node_id)
);
CREATE INDEX IF NOT EXISTS idx_airport_node_origins_node ON airport_node_origins(node_id, active);
CREATE TABLE IF NOT EXISTS shared_legacy_node_refs (
    user_id INTEGER NOT NULL,
    airport_id INTEGER NOT NULL,
    legacy_key TEXT NOT NULL,
    node_id TEXT NOT NULL DEFAULT '',
    invalid_reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (user_id, airport_id, legacy_key, node_id)
);
CREATE TABLE IF NOT EXISTS node_reference_issues (
    user_id INTEGER NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    legacy_key TEXT NOT NULL,
    invalid_reason TEXT NOT NULL,
    PRIMARY KEY (user_id, resource_type, resource_id, legacy_key)
);
CREATE TABLE IF NOT EXISTS shared_node_facts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id TEXT NOT NULL REFERENCES shared_nodes(node_id),
    probe_kind TEXT NOT NULL,
    options_version TEXT NOT NULL,
    effective_at TEXT NOT NULL,
    finished_at TEXT NOT NULL,
    result_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_shared_node_facts_latest ON shared_node_facts(node_id, probe_kind, effective_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS shared_node_tags (
    node_id TEXT NOT NULL REFERENCES shared_nodes(node_id),
    tag TEXT NOT NULL,
    PRIMARY KEY (node_id, tag)
);
CREATE TABLE IF NOT EXISTS shared_node_migrations (
    version INTEGER PRIMARY KEY,
    completed_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS job_requests (
    job_id INTEGER NOT NULL,
    requester_user_id INTEGER NOT NULL,
    parent_job_id INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL,
    PRIMARY KEY (job_id, requester_user_id, parent_job_id)
);
