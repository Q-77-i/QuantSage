-- +goose Up
-- P6-Sm S0 baseline: dedicated schema for the shared simulated market.
-- Full tables (markets, accounts, ledger, orders, trades, engine journal,
-- season settlements, adjustment requests, reconciliation, surveillance)
-- land in S1 per docs/specs/P6-Sm.md §5. This baseline only isolates the
-- namespace so the existing public schema and Python init_schema are untouched.
CREATE SCHEMA IF NOT EXISTS market;

-- +goose Down
DROP SCHEMA IF EXISTS market;
