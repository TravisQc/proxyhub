-- Preserve only the evidence required for safe one-time process retirement.
CREATE TABLE IF NOT EXISTS legacy_xray_retirements (
    user_id INTEGER PRIMARY KEY,
    port INTEGER NOT NULL,
    config_path TEXT NOT NULL,
    pid INTEGER NOT NULL,
    status TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);
