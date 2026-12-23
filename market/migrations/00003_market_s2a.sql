-- +goose Up
-- P6-Sm S2a (SPEC §5.8): multi-day trading, T+1 unlock progress, sell-fill
-- realized PnL, phase clock timestamp, and per-market engine keys.
--
-- Engine journal / snapshot / lease keys are scoped by market_id so multiple
-- seasons can coexist in one database with their own shard_id=0..n.

ALTER TABLE market.engine_journal DROP CONSTRAINT IF EXISTS engine_journal_pkey;
ALTER TABLE market.engine_journal ADD PRIMARY KEY (market_id, shard_id, seq);

ALTER TABLE market.engine_snapshots DROP CONSTRAINT IF EXISTS engine_snapshots_pkey;
ALTER TABLE market.engine_snapshots ADD PRIMARY KEY (market_id, shard_id, seq);

ALTER TABLE market.shard_leases DROP CONSTRAINT IF EXISTS shard_leases_pkey;
ALTER TABLE market.shard_leases ADD PRIMARY KEY (market_id, shard_id);

ALTER TABLE market.engine_commands DROP CONSTRAINT IF EXISTS engine_commands_command_type_check;
ALTER TABLE market.engine_commands ADD CONSTRAINT engine_commands_command_type_check
    CHECK (command_type IN ('SUBMIT_ORDER','CANCEL_ORDER','SESSION_PHASE','HALT_SYMBOL','RESUME_SYMBOL','EXPIRE_DAY','NEW_DAY'));

ALTER TABLE market.markets
    ADD COLUMN IF NOT EXISTS phase_started_at TIMESTAMPTZ NOT NULL DEFAULT now();

ALTER TABLE market.position_lots
    ADD COLUMN IF NOT EXISTS unlocked_qty BIGINT NOT NULL DEFAULT 0
        CHECK (unlocked_qty >= 0 AND unlocked_qty <= qty);

-- Lots that are already sellable at the market's current trade date were
-- available (initial allocations / adjustments), not T+1 locked buys.
UPDATE market.position_lots pl
SET unlocked_qty = pl.qty
FROM market.markets m
WHERE m.id = pl.market_id
  AND pl.sellable_date <= m.trade_date
  AND pl.qty > 0
  AND pl.unlocked_qty = 0;

ALTER TABLE market.trades
    ADD COLUMN IF NOT EXISTS sell_realized_pnl BIGINT NOT NULL DEFAULT 0;

-- +goose Down
-- Forward-only migration for the local market schema; no down statements.
