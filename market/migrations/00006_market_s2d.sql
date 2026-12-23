-- +goose Up
-- P6-Sm S2d (SPEC §5.11): daily strategy decision runs. One row per binding and
-- trade_date; status running/done/failed guards the once-per-day trigger.

CREATE TABLE IF NOT EXISTS market.strategy_runs (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    binding_id UUID NOT NULL REFERENCES market.strategy_bindings(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    trade_date DATE NOT NULL,
    decision_time TEXT NOT NULL DEFAULT 'pre_open',
    status TEXT NOT NULL CHECK (status IN ('running','done','failed')),
    symbol TEXT NOT NULL DEFAULT '',
    signal_count INT NOT NULL DEFAULT 0,
    order_count INT NOT NULL DEFAULT 0,
    rejected_count INT NOT NULL DEFAULT 0,
    signals JSONB NOT NULL DEFAULT '[]'::jsonb,
    order_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    error_code TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ NULL,
    UNIQUE (binding_id, trade_date)
);
CREATE INDEX IF NOT EXISTS strategy_runs_market_day_idx
    ON market.strategy_runs (market_id, trade_date, binding_id);

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
