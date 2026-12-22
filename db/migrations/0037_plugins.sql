-- Plugin runtime persisted state and per-task override rows.
-- Reversible via DROP TABLE IF EXISTS task_plugins, plugins.
CREATE TABLE IF NOT EXISTS plugins (
    id          TEXT PRIMARY KEY,
    enabled     BOOLEAN NOT NULL DEFAULT FALSE,
    config_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS task_plugins (
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    plugin_id   TEXT NOT NULL,
    enabled     BOOLEAN NOT NULL,
    config_json JSONB,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (task_id, plugin_id)
);
