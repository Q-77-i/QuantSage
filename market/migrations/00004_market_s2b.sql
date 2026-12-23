-- +goose Up
-- P6-Sm S2b (SPEC §5.9): AI population boundary application versioning and
-- per-AI / per-day decision sequence state for deterministic replay.

ALTER TABLE market.ai_population_config
    ADD COLUMN IF NOT EXISTS applied_version INT NOT NULL DEFAULT 0;
ALTER TABLE market.ai_population_config
    ADD COLUMN IF NOT EXISTS applied_at TIMESTAMPTZ NULL;

CREATE TABLE IF NOT EXISTS market.ai_runner_state (
    ai_id UUID NOT NULL REFERENCES market.ai_participants(id) ON DELETE CASCADE,
    trade_date DATE NOT NULL,
    decision_seq BIGINT NOT NULL DEFAULT 0 CHECK (decision_seq >= 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ai_id, trade_date)
);

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
