-- +goose Up
-- P6-Sm S4b (SPEC §5.14): transactional outbox for WS dirty notifications,
-- relay-owned per-channel sequence, durable WS message log / publish outbox,
-- and API instance channel interests.

CREATE TABLE IF NOT EXISTS market.outbox_events (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    topic TEXT NOT NULL CHECK (topic IN ('market', 'symbol', 'account')),
    symbol TEXT NOT NULL DEFAULT '',
    account_id UUID NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    relayed_at TIMESTAMPTZ NULL
);
CREATE INDEX IF NOT EXISTS outbox_events_pending_idx
    ON market.outbox_events (id) WHERE relayed_at IS NULL;
CREATE INDEX IF NOT EXISTS outbox_events_market_idx
    ON market.outbox_events (market_id, id);

CREATE TABLE IF NOT EXISTS market.ws_channel_state (
    channel_key TEXT PRIMARY KEY,
    market_id UUID NOT NULL,
    account_id TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL,
    seq BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS market.ws_messages (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL,
    channel_key TEXT NOT NULL,
    channel TEXT NOT NULL,
    seq BIGINT NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('snapshot', 'delta')),
    data JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ NULL,
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    UNIQUE (channel_key, seq)
);
CREATE INDEX IF NOT EXISTS ws_messages_channel_seq_idx
    ON market.ws_messages (channel_key, seq);
CREATE INDEX IF NOT EXISTS ws_messages_pending_idx
    ON market.ws_messages (id) WHERE published_at IS NULL;

CREATE TABLE IF NOT EXISTS market.ws_channel_interests (
    instance_id TEXT NOT NULL,
    channel_key TEXT NOT NULL,
    market_id UUID NOT NULL,
    account_id TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (instance_id, channel_key)
);
CREATE INDEX IF NOT EXISTS ws_channel_interests_expires_idx
    ON market.ws_channel_interests (expires_at);

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
