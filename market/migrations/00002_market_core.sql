-- +goose Up
-- P6-Sm S1c: complete market schema (SPEC §5).
-- All money/price/quantity columns are BIGINT integer cents/shares.
-- Append-only history tables: order_events, trades, ledger_tx, ledger_entries,
-- engine_journal, admin_audit, season_settlements.

CREATE TABLE IF NOT EXISTS market.markets (
    id UUID PRIMARY KEY,
    name TEXT NOT NULL,
    season_no INT NOT NULL DEFAULT 1,
    status TEXT NOT NULL CHECK (status IN ('draft','preopen','trading','closing_freezing','closed','settled','archived')),
    start_date DATE NOT NULL,
    end_date DATE NOT NULL,
    trade_date DATE NOT NULL,
    phase TEXT NOT NULL CHECK (phase IN ('pre_open','opening_auction','continuous','lunch_break','closing_auction','closed')),
    phase_seq BIGINT NOT NULL DEFAULT 0,
    time_scale NUMERIC NOT NULL DEFAULT 1,
    rules JSONB NOT NULL DEFAULT '{}'::jsonb,
    season_label TEXT NOT NULL DEFAULT '',
    settlement_id UUID NULL,
    opened_at TIMESTAMPTZ NULL,
    freezing_at TIMESTAMPTZ NULL,
    settled_at TIMESTAMPTZ NULL,
    archived_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (end_date >= start_date)
);

CREATE TABLE IF NOT EXISTS market.market_symbols (
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    symbol TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    shard_id INT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','halted','delisted')),
    board_limit_pct NUMERIC(8,4) NULL,
    is_st BOOLEAN NOT NULL DEFAULT FALSE,
    prev_close BIGINT NULL,
    last_price BIGINT NULL,
    issued_shares BIGINT NULL,
    float_shares BIGINT NULL,
    halt_reason TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (market_id, symbol)
);
CREATE INDEX IF NOT EXISTS market_symbols_shard_idx ON market.market_symbols (market_id, shard_id);
CREATE INDEX IF NOT EXISTS market_symbols_status_idx ON market.market_symbols (market_id, status);

CREATE TABLE IF NOT EXISTS market.trading_days (
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    trade_date DATE NOT NULL,
    status TEXT NOT NULL DEFAULT 'scheduled' CHECK (status IN ('scheduled','open','closed','settled')),
    opened_at TIMESTAMPTZ NULL,
    closed_at TIMESTAMPTZ NULL,
    settled_at TIMESTAMPTZ NULL,
    phase TEXT NULL,
    calendar_source TEXT NULL,
    PRIMARY KEY (market_id, trade_date)
);

CREATE TABLE IF NOT EXISTS market.symbol_days (
    market_id UUID NOT NULL,
    symbol TEXT NOT NULL,
    trade_date DATE NOT NULL,
    prev_close BIGINT NOT NULL CHECK (prev_close > 0),
    limit_up BIGINT NOT NULL,
    limit_down BIGINT NOT NULL,
    open BIGINT NULL,
    high BIGINT NULL,
    low BIGINT NULL,
    close BIGINT NULL,
    volume BIGINT NOT NULL DEFAULT 0 CHECK (volume >= 0),
    amount BIGINT NOT NULL DEFAULT 0 CHECK (amount >= 0),
    trade_count BIGINT NOT NULL DEFAULT 0 CHECK (trade_count >= 0),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','halted','closed')),
    PRIMARY KEY (market_id, symbol, trade_date),
    FOREIGN KEY (market_id, symbol) REFERENCES market.market_symbols(market_id, symbol) ON DELETE CASCADE,
    CHECK (limit_up >= limit_down),
    CHECK (limit_down > 0)
);

CREATE TABLE IF NOT EXISTS market.accounts (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    owner_type TEXT NOT NULL CHECK (owner_type IN ('user','ai','system')),
    owner_id TEXT NOT NULL,
    user_id BIGINT NULL REFERENCES public.users(id),
    display_name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','frozen','retired')),
    risk_tier TEXT NOT NULL DEFAULT 'standard',
    entered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    entry_trade_date DATE NOT NULL,
    initial_capital BIGINT NOT NULL CHECK (initial_capital >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    retired_at TIMESTAMPTZ NULL,
    UNIQUE (market_id, owner_type, owner_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS accounts_market_user_uidx ON market.accounts (market_id, user_id) WHERE user_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS market.ai_participants (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL UNIQUE REFERENCES market.accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    style TEXT NOT NULL,
    identity TEXT NOT NULL,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    seed BIGINT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','retired')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    retired_at TIMESTAMPTZ NULL,
    UNIQUE (market_id, name)
);

CREATE TABLE IF NOT EXISTS market.ai_population_config (
    market_id UUID PRIMARY KEY REFERENCES market.markets(id) ON DELETE CASCADE,
    targets JSONB NOT NULL DEFAULT '{}'::jsonb,
    version INT NOT NULL DEFAULT 1,
    updated_by BIGINT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    note TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS market.strategy_bindings (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    strategy_id UUID NOT NULL,
    strategy_version INT NOT NULL,
    backtest_run_id UUID NOT NULL,
    mode TEXT NOT NULL DEFAULT 'daily_open' CHECK (mode IN ('daily_open')),
    decision_time TEXT NOT NULL DEFAULT 'pre_open',
    params JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','revoked')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS strategy_bindings_active_uidx ON market.strategy_bindings (account_id) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS market.ledger_accounts (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    system_kind TEXT NULL CHECK (system_kind IN ('cash_issuer','securities_issuer','fee_income')),
    asset_type TEXT NOT NULL CHECK (asset_type IN ('CNY','STOCK')),
    symbol TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((asset_type = 'CNY' AND symbol IS NULL) OR (asset_type = 'STOCK' AND symbol IS NOT NULL)),
    CHECK ((account_id IS NOT NULL AND system_kind IS NULL) OR (account_id IS NULL AND system_kind IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS ledger_accounts_participant_uidx
    ON market.ledger_accounts (account_id, asset_type, COALESCE(symbol, '')) WHERE account_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS ledger_accounts_system_uidx
    ON market.ledger_accounts (market_id, system_kind, COALESCE(symbol, '')) WHERE system_kind IS NOT NULL;
CREATE INDEX IF NOT EXISTS ledger_accounts_market_idx ON market.ledger_accounts (market_id);

CREATE TABLE IF NOT EXISTS market.balances (
    ledger_account_id UUID NOT NULL REFERENCES market.ledger_accounts(id) ON DELETE CASCADE,
    bucket TEXT NOT NULL CHECK (bucket IN ('available','frozen','locked')),
    amount BIGINT NOT NULL DEFAULT 0,
    version BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ledger_account_id, bucket)
);

CREATE TABLE IF NOT EXISTS market.ledger_tx (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    tx_type TEXT NOT NULL CHECK (tx_type IN ('genesis_funding','initial_allocation','freeze_buy','freeze_sell','settle_trade','release','unlock_t1','adjustment')),
    ref_type TEXT NOT NULL DEFAULT '',
    ref_id TEXT NOT NULL DEFAULT '',
    idempotency_key TEXT NOT NULL,
    engine_seq BIGINT NULL,
    adjustment_request_id UUID NULL,
    actor_user_id BIGINT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (market_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS ledger_tx_market_created_idx ON market.ledger_tx (market_id, created_at, id);

CREATE TABLE IF NOT EXISTS market.ledger_entries (
    id BIGSERIAL PRIMARY KEY,
    tx_id UUID NOT NULL REFERENCES market.ledger_tx(id) ON DELETE CASCADE,
    line_no SMALLINT NOT NULL CHECK (line_no > 0),
    ledger_account_id UUID NOT NULL REFERENCES market.ledger_accounts(id),
    bucket TEXT NOT NULL CHECK (bucket IN ('available','frozen','locked')),
    delta BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tx_id, line_no)
);
CREATE INDEX IF NOT EXISTS ledger_entries_account_idx ON market.ledger_entries (ledger_account_id, id);

CREATE TABLE IF NOT EXISTS market.orders (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id),
    client_order_id TEXT NOT NULL,
    request_fingerprint TEXT NOT NULL,
    symbol TEXT NOT NULL,
    shard_id INT NOT NULL,
    trade_date DATE NOT NULL,
    side TEXT NOT NULL CHECK (side IN ('buy','sell')),
    order_type TEXT NOT NULL CHECK (order_type IN ('limit','market')),
    tif TEXT NOT NULL CHECK (tif IN ('day','ioc')),
    price BIGINT NULL,
    qty BIGINT NOT NULL CHECK (qty > 0),
    filled_qty BIGINT NOT NULL DEFAULT 0 CHECK (filled_qty >= 0 AND filled_qty <= qty),
    remaining_qty BIGINT NOT NULL CHECK (remaining_qty >= 0),
    avg_fill_price NUMERIC(18,4) NULL,
    status TEXT NOT NULL CHECK (status IN ('QUEUED','OPEN','PARTIALLY_FILLED','PENDING_CANCEL','FILLED','CANCELLED','EXPIRED','REJECTED')),
    reject_code TEXT NULL,
    reject_reason TEXT NULL,
    reservation_id UUID NULL,
    origin TEXT NOT NULL DEFAULT 'manual' CHECK (origin IN ('manual','strategy','ai','admin')),
    strategy_id UUID NULL,
    strategy_version INT NULL,
    backtest_run_id UUID NULL,
    engine_seq BIGINT NULL,
    queued_at TIMESTAMPTZ NULL,
    terminal_at TIMESTAMPTZ NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    version BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (account_id, client_order_id),
    CHECK (filled_qty + remaining_qty <= qty),
    CHECK (status NOT IN ('FILLED','CANCELLED','EXPIRED','REJECTED') OR remaining_qty = 0),
    CHECK (status IN ('FILLED','CANCELLED','EXPIRED','REJECTED') OR remaining_qty = qty - filled_qty),
    CHECK (order_type <> 'market' OR (tif = 'ioc' AND price IS NULL)),
    CHECK (order_type <> 'limit' OR (price IS NOT NULL AND price > 0))
);
CREATE INDEX IF NOT EXISTS orders_account_created_idx ON market.orders (market_id, account_id, created_at DESC);
CREATE INDEX IF NOT EXISTS orders_symbol_status_idx ON market.orders (market_id, symbol, status, trade_date);
CREATE INDEX IF NOT EXISTS orders_engine_seq_idx ON market.orders (market_id, engine_seq);
CREATE INDEX IF NOT EXISTS orders_shard_status_idx ON market.orders (shard_id, status);

CREATE TABLE IF NOT EXISTS market.trades (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    shard_id INT NOT NULL,
    symbol TEXT NOT NULL,
    trade_date DATE NOT NULL,
    price BIGINT NOT NULL CHECK (price > 0),
    qty BIGINT NOT NULL CHECK (qty > 0),
    buy_order_id UUID NOT NULL REFERENCES market.orders(id),
    sell_order_id UUID NOT NULL REFERENCES market.orders(id),
    buy_account_id UUID NOT NULL REFERENCES market.accounts(id),
    sell_account_id UUID NOT NULL REFERENCES market.accounts(id),
    aggressor_side TEXT NOT NULL CHECK (aggressor_side IN ('buy','sell','auction')),
    buy_commission BIGINT NOT NULL DEFAULT 0 CHECK (buy_commission >= 0),
    buy_stamp_tax BIGINT NOT NULL DEFAULT 0 CHECK (buy_stamp_tax >= 0),
    sell_commission BIGINT NOT NULL DEFAULT 0 CHECK (sell_commission >= 0),
    sell_stamp_tax BIGINT NOT NULL DEFAULT 0 CHECK (sell_stamp_tax >= 0),
    engine_trade_id TEXT NOT NULL,
    engine_seq BIGINT NOT NULL,
    settlement_status TEXT NOT NULL DEFAULT 'pending' CHECK (settlement_status IN ('pending','settled','failed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    settled_at TIMESTAMPTZ NULL,
    UNIQUE (market_id, shard_id, trade_date, engine_trade_id),
    CHECK (buy_account_id <> sell_account_id)
);
CREATE INDEX IF NOT EXISTS trades_symbol_seq_idx ON market.trades (market_id, symbol, trade_date, engine_seq);
CREATE INDEX IF NOT EXISTS trades_engine_seq_idx ON market.trades (shard_id, engine_seq);
CREATE INDEX IF NOT EXISTS trades_settlement_idx ON market.trades (market_id, settlement_status);

CREATE TABLE IF NOT EXISTS market.positions (
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    symbol TEXT NOT NULL,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    total_qty BIGINT NOT NULL DEFAULT 0 CHECK (total_qty >= 0),
    available_qty BIGINT NOT NULL DEFAULT 0 CHECK (available_qty >= 0),
    frozen_qty BIGINT NOT NULL DEFAULT 0 CHECK (frozen_qty >= 0),
    locked_qty BIGINT NOT NULL DEFAULT 0 CHECK (locked_qty >= 0),
    avg_cost NUMERIC(18,4) NULL,
    realized_pnl BIGINT NOT NULL DEFAULT 0,
    version BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, symbol),
    CHECK (total_qty = available_qty + frozen_qty + locked_qty)
);

CREATE TABLE IF NOT EXISTS market.position_lots (
    id UUID PRIMARY KEY,
    lot_seq BIGSERIAL NOT NULL UNIQUE,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    symbol TEXT NOT NULL,
    trade_id UUID NULL REFERENCES market.trades(id),
    buy_fill_id UUID NULL,
    buy_date DATE NOT NULL,
    sellable_date DATE NOT NULL,
    qty BIGINT NOT NULL CHECK (qty > 0),
    remaining_qty BIGINT NOT NULL CHECK (remaining_qty >= 0),
    frozen_qty BIGINT NOT NULL DEFAULT 0 CHECK (frozen_qty >= 0),
    cost_price BIGINT NOT NULL DEFAULT 0 CHECK (cost_price >= 0),
    cost_fees BIGINT NOT NULL DEFAULT 0 CHECK (cost_fees >= 0),
    cost_basis_remaining BIGINT NOT NULL DEFAULT 0 CHECK (cost_basis_remaining >= 0),
    realized_pnl BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (frozen_qty <= remaining_qty),
    CHECK (remaining_qty <= qty)
);
CREATE INDEX IF NOT EXISTS position_lots_fifo_idx ON market.position_lots (account_id, symbol, sellable_date, buy_date, lot_seq);

CREATE TABLE IF NOT EXISTS market.reservations (
    id UUID PRIMARY KEY,
    order_id UUID NOT NULL UNIQUE REFERENCES market.orders(id) ON DELETE CASCADE,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    side TEXT NOT NULL CHECK (side IN ('buy','sell')),
    symbol TEXT NOT NULL,
    cash_reserved BIGINT NOT NULL DEFAULT 0 CHECK (cash_reserved >= 0),
    cash_remaining BIGINT NOT NULL DEFAULT 0 CHECK (cash_remaining >= 0),
    security_reserved BIGINT NOT NULL DEFAULT 0 CHECK (security_reserved >= 0),
    security_remaining BIGINT NOT NULL DEFAULT 0 CHECK (security_remaining >= 0),
    status TEXT NOT NULL DEFAULT 'held' CHECK (status IN ('held','released')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (cash_remaining <= cash_reserved),
    CHECK (security_remaining <= security_reserved),
    CHECK (status <> 'released' OR (cash_remaining = 0 AND security_remaining = 0))
);
CREATE INDEX IF NOT EXISTS reservations_account_status_idx ON market.reservations (account_id, status);
CREATE INDEX IF NOT EXISTS reservations_symbol_status_idx ON market.reservations (market_id, symbol, status);

CREATE TABLE IF NOT EXISTS market.reservation_lots (
    reservation_id UUID NOT NULL REFERENCES market.reservations(id) ON DELETE CASCADE,
    lot_id UUID NOT NULL REFERENCES market.position_lots(id) ON DELETE RESTRICT,
    qty BIGINT NOT NULL CHECK (qty > 0),
    consumed_qty BIGINT NOT NULL DEFAULT 0 CHECK (consumed_qty >= 0),
    PRIMARY KEY (reservation_id, lot_id),
    CHECK (consumed_qty <= qty)
);

CREATE TABLE IF NOT EXISTS market.order_fills (
    id UUID PRIMARY KEY,
    trade_id UUID NOT NULL REFERENCES market.trades(id) ON DELETE CASCADE,
    order_id UUID NOT NULL REFERENCES market.orders(id),
    account_id UUID NOT NULL REFERENCES market.accounts(id),
    side TEXT NOT NULL CHECK (side IN ('buy','sell')),
    price BIGINT NOT NULL CHECK (price > 0),
    qty BIGINT NOT NULL CHECK (qty > 0),
    commission BIGINT NOT NULL DEFAULT 0 CHECK (commission >= 0),
    stamp_tax BIGINT NOT NULL DEFAULT 0 CHECK (stamp_tax >= 0),
    cash_amount BIGINT NOT NULL DEFAULT 0,
    settled_tx_id UUID NULL REFERENCES market.ledger_tx(id),
    settlement_status TEXT NOT NULL DEFAULT 'pending' CHECK (settlement_status IN ('pending','settled','failed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    settled_at TIMESTAMPTZ NULL,
    UNIQUE (trade_id, order_id)
);
CREATE INDEX IF NOT EXISTS order_fills_order_idx ON market.order_fills (order_id);
CREATE INDEX IF NOT EXISTS order_fills_account_idx ON market.order_fills (account_id);

CREATE TABLE IF NOT EXISTS market.settlement_tasks (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    shard_id INT NOT NULL,
    engine_seq BIGINT NOT NULL,
    event_id UUID NOT NULL UNIQUE,
    engine_event_id TEXT NOT NULL,
    task_type TEXT NOT NULL CHECK (task_type IN ('SETTLE_TRADE','RELEASE_RESERVATION','UNLOCK_T1')),
    trade_id UUID NULL REFERENCES market.trades(id),
    order_id UUID NULL REFERENCES market.orders(id),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done','failed')),
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at TIMESTAMPTZ NULL
);
CREATE INDEX IF NOT EXISTS settlement_tasks_pending_idx ON market.settlement_tasks (shard_id, engine_seq, id) WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS market.settled_events (
    event_id UUID PRIMARY KEY,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS market.order_events (
    order_id UUID NOT NULL REFERENCES market.orders(id) ON DELETE CASCADE,
    seq INT NOT NULL CHECK (seq > 0),
    event_type TEXT NOT NULL,
    from_status TEXT NULL,
    to_status TEXT NULL,
    trade_id UUID NULL REFERENCES market.trades(id),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    engine_seq BIGINT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (order_id, seq)
);
CREATE INDEX IF NOT EXISTS order_events_order_created_idx ON market.order_events (order_id, created_at);

CREATE TABLE IF NOT EXISTS market.engine_commands (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    shard_id INT NOT NULL,
    command_type TEXT NOT NULL CHECK (command_type IN ('SUBMIT_ORDER','CANCEL_ORDER','SESSION_PHASE','HALT_SYMBOL','RESUME_SYMBOL','EXPIRE_DAY')),
    payload JSONB NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at TIMESTAMPTZ NULL
);
CREATE INDEX IF NOT EXISTS engine_commands_pending_idx ON market.engine_commands (shard_id, id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS engine_commands_market_idx ON market.engine_commands (market_id, id);

CREATE TABLE IF NOT EXISTS market.engine_journal (
    shard_id INT NOT NULL,
    seq BIGINT NOT NULL CHECK (seq > 0),
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    epoch BIGINT NOT NULL DEFAULT 0,
    event_type TEXT NOT NULL,
    payload JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (shard_id, seq)
);
CREATE INDEX IF NOT EXISTS engine_journal_market_idx ON market.engine_journal (market_id, shard_id, seq);

CREATE TABLE IF NOT EXISTS market.engine_snapshots (
    shard_id INT NOT NULL,
    seq BIGINT NOT NULL CHECK (seq >= 0),
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    epoch BIGINT NOT NULL DEFAULT 0,
    state BYTEA NOT NULL,
    state_hash TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (shard_id, seq)
);
CREATE INDEX IF NOT EXISTS engine_snapshots_market_idx ON market.engine_snapshots (market_id, shard_id, seq DESC);

CREATE TABLE IF NOT EXISTS market.shard_leases (
    shard_id INT PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    leader_id TEXT NOT NULL DEFAULT '',
    epoch BIGINT NOT NULL DEFAULT 0,
    expires_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE market.orders
    ADD CONSTRAINT orders_reservation_fk FOREIGN KEY (reservation_id) REFERENCES market.reservations(id);

CREATE TABLE IF NOT EXISTS market.adjustment_requests (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    target_account_id UUID NOT NULL REFERENCES market.accounts(id),
    target_ledger_account_id UUID NOT NULL REFERENCES market.ledger_accounts(id),
    contra_ledger_account_id UUID NOT NULL REFERENCES market.ledger_accounts(id),
    adjustment_type TEXT NOT NULL DEFAULT 'manual',
    asset_type TEXT NOT NULL CHECK (asset_type IN ('CNY','STOCK')),
    symbol TEXT NULL,
    delta_amount BIGINT NOT NULL CHECK (delta_amount <> 0),
    reason TEXT NOT NULL CHECK (length(reason) > 0),
    related_ref_type TEXT NOT NULL DEFAULT '',
    related_ref_id TEXT NOT NULL DEFAULT '',
    before_balance JSONB NOT NULL,
    after_balance JSONB NOT NULL,
    requested_by BIGINT NULL,
    requested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    idempotency_key TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('validated','applied','rejected')),
    executed_tx_id UUID NULL REFERENCES market.ledger_tx(id),
    executed_at TIMESTAMPTZ NULL,
    approval_required BOOLEAN NOT NULL DEFAULT FALSE,
    approval_status TEXT NULL,
    approved_by BIGINT NULL,
    approved_at TIMESTAMPTZ NULL,
    UNIQUE (market_id, idempotency_key)
);
CREATE INDEX IF NOT EXISTS adjustment_requests_account_idx ON market.adjustment_requests (market_id, target_account_id, requested_at DESC);
CREATE INDEX IF NOT EXISTS adjustment_requests_status_idx ON market.adjustment_requests (status);

CREATE TABLE IF NOT EXISTS market.admin_audit (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    actor_user_id BIGINT NULL,
    action TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS admin_audit_market_idx ON market.admin_audit (market_id, created_at, id);

CREATE TABLE IF NOT EXISTS market.reconciliation_runs (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    trade_date DATE NULL,
    scope TEXT NOT NULL CHECK (scope IN ('daily','on_demand','startup','season_close')),
    status TEXT NOT NULL CHECK (status IN ('running','passed','failed')),
    summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    triggered_by TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ NULL
);
CREATE TABLE IF NOT EXISTS market.reconciliation_breaks (
    id BIGSERIAL PRIMARY KEY,
    run_id UUID NOT NULL REFERENCES market.reconciliation_runs(id) ON DELETE CASCADE,
    check_name TEXT NOT NULL,
    severity TEXT NOT NULL DEFAULT 'error',
    entity_type TEXT NOT NULL DEFAULT '',
    entity_id TEXT NOT NULL DEFAULT '',
    expected JSONB NULL,
    actual JSONB NULL,
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','resolved','waived')),
    resolution_type TEXT NULL CHECK (resolution_type IN ('projection_rebuild','adjustment','waived')),
    resolution_note TEXT NOT NULL DEFAULT '',
    resolved_at TIMESTAMPTZ NULL
);

CREATE TABLE IF NOT EXISTS market.surveillance_daily (
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    trade_date DATE NOT NULL,
    order_count INT NOT NULL DEFAULT 0,
    cancel_count INT NOT NULL DEFAULT 0,
    cancel_rate NUMERIC(10,4) NOT NULL DEFAULT 0,
    trade_count INT NOT NULL DEFAULT 0,
    volume BIGINT NOT NULL DEFAULT 0,
    max_order_value BIGINT NOT NULL DEFAULT 0,
    max_position_ratio NUMERIC(10,4) NOT NULL DEFAULT 0,
    max_symbol_participation NUMERIC(10,4) NOT NULL DEFAULT 0,
    self_trade_attempt_count INT NOT NULL DEFAULT 0,
    alerts JSONB NOT NULL DEFAULT '[]'::jsonb,
    PRIMARY KEY (account_id, market_id, trade_date)
);
CREATE TABLE IF NOT EXISTS market.surveillance_alerts (
    id BIGSERIAL PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    symbol TEXT NULL,
    alert_type TEXT NOT NULL,
    severity TEXT NOT NULL DEFAULT 'warning',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    action_taken TEXT NOT NULL DEFAULT 'warn' CHECK (action_taken IN ('warn','reject','pause')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ NULL
);

CREATE TABLE IF NOT EXISTS market.season_settlements (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL UNIQUE REFERENCES market.markets(id) ON DELETE CASCADE,
    season_no INT NOT NULL,
    start_date DATE NOT NULL,
    end_date DATE NOT NULL,
    settled_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    report JSONB NOT NULL,
    report_hash TEXT NOT NULL,
    leaderboard_snapshot_id UUID NULL,
    reconciliation_run_id UUID NULL,
    generated_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS market.leaderboard_snapshots (
    id UUID PRIMARY KEY,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    trade_date DATE NULL,
    scope TEXT NOT NULL CHECK (scope IN ('season_final','daily','league')),
    ranking_metric TEXT NOT NULL DEFAULT 'normalized_return',
    rows JSONB NOT NULL DEFAULT '[]'::jsonb,
    generated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS market.account_equity_daily (
    account_id UUID NOT NULL REFERENCES market.accounts(id) ON DELETE CASCADE,
    trade_date DATE NOT NULL,
    market_id UUID NOT NULL REFERENCES market.markets(id) ON DELETE CASCADE,
    cash_available BIGINT NOT NULL DEFAULT 0,
    cash_frozen BIGINT NOT NULL DEFAULT 0,
    market_value BIGINT NOT NULL DEFAULT 0,
    equity BIGINT NOT NULL DEFAULT 0,
    net_deposits BIGINT NOT NULL DEFAULT 0,
    entry_trade_date DATE NULL,
    active_days INT NOT NULL DEFAULT 0,
    absolute_return_pct NUMERIC(18,8) NULL,
    normalized_return_pct NUMERIC(18,8) NULL,
    sample_sufficient BOOLEAN NOT NULL DEFAULT FALSE,
    peak_equity BIGINT NULL,
    drawdown_pct NUMERIC(18,8) NULL,
    fees_paid BIGINT NOT NULL DEFAULT 0,
    turnover BIGINT NOT NULL DEFAULT 0,
    sharpe NUMERIC(18,8) NULL,
    win_rate NUMERIC(18,8) NULL,
    PRIMARY KEY (account_id, trade_date)
);

-- +goose Down
DROP SCHEMA IF EXISTS market CASCADE;
