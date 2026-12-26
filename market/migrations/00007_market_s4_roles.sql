-- +goose Up
-- P6-Sm S4a (SPEC §5.13): role leases for multi-instance control-plane roles.
-- Global singleton roles (controller / ai / surveillance / strategy / reconciler)
-- use market_id=00000000-0000-0000-0000-000000000000 and shard_id=-1; settler
-- leases are keyed by (market_id, shard_id). The engine continues to use
-- market.shard_leases.

CREATE TABLE IF NOT EXISTS market.role_leases (
    role TEXT NOT NULL,
    market_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000'::uuid,
    shard_id INT NOT NULL DEFAULT -1,
    leader_id TEXT NOT NULL,
    epoch BIGINT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (role, market_id, shard_id)
);

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
