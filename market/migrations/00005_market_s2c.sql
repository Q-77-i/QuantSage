-- +goose Up
-- P6-Sm S2c (SPEC §5.10): per-symbol position ratio (shares / float shares) in
-- surveillance_daily. The existing max_position_ratio (market value / equity)
-- column keeps its original meaning.

ALTER TABLE market.surveillance_daily
    ADD COLUMN IF NOT EXISTS max_symbol_position_ratio NUMERIC(10,4) NOT NULL DEFAULT 0;

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
