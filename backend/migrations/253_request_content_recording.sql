-- Model request content is kept separately from usage/billing statistics.
-- Bodies are gzip-compressed and AES-GCM-encrypted independent chunks.
CREATE TABLE IF NOT EXISTS request_content_logs (
    id TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL,
    request_id TEXT NOT NULL DEFAULT '',
    parent_id TEXT NOT NULL DEFAULT '',
    user_id BIGINT NOT NULL DEFAULT 0,
    api_key_id BIGINT NOT NULL DEFAULT 0,
    account_id BIGINT NOT NULL DEFAULT 0,
    platform TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL,
    capture_state TEXT NOT NULL,
    metadata JSONB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_request_content_time ON request_content_logs (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_request_content_request ON request_content_logs (request_id, api_key_id);
CREATE INDEX IF NOT EXISTS idx_request_content_key_time ON request_content_logs (api_key_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_content_account_time ON request_content_logs (account_id, created_at DESC);
CREATE TABLE IF NOT EXISTS request_content_chunks (
    log_id TEXT NOT NULL REFERENCES request_content_logs(id) ON DELETE CASCADE,
    direction TEXT NOT NULL CHECK (direction IN ('input', 'output')),
    seq INTEGER NOT NULL CHECK (seq >= 0),
    data TEXT NOT NULL,
    PRIMARY KEY (log_id, direction, seq)
);
