package marketpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"quantsage/market/internal/ai"
	"quantsage/market/internal/domain"
	"quantsage/market/internal/engine"
)

// ErrAIPopulationConflict marks an optimistic-lock version mismatch on
// PUT ai-population.
var ErrAIPopulationConflict = errors.New("ai population version conflict")

// AIPopulationTarget is one (identity, style) population target.
type AIPopulationTarget struct {
	Identity string     `json:"identity"`
	Style    string     `json:"style"`
	Count    int        `json:"count"`
	Config   *ai.Config `json:"config,omitempty"`
}

// AIPopulationState is the persisted ai-population configuration view.
type AIPopulationState struct {
	MarketID       string               `json:"market_id"`
	Targets        []AIPopulationTarget `json:"targets"`
	Version        int                  `json:"version"`
	AppliedVersion int                  `json:"applied_version"`
	UpdatedBy      *int64               `json:"updated_by"`
	UpdatedAt      *string              `json:"updated_at"`
	AppliedAt      *string              `json:"applied_at"`
	Note           string               `json:"note"`
}

// AIParticipantView is the admin-facing AI participant record (includes seed /
// config; ordinary participants endpoint never exposes these).
type AIParticipantView struct {
	AIID      string          `json:"ai_id"`
	AccountID string          `json:"account_id"`
	Name      string          `json:"name"`
	Style     string          `json:"style"`
	Identity  string          `json:"identity"`
	Status    string          `json:"status"`
	Seed      int64           `json:"seed"`
	Config    json.RawMessage `json:"config"`
	CreatedAt string          `json:"created_at"`
	RetiredAt *string         `json:"retired_at"`
}

const maxAIPopulationTotal = 1000

func normalizeAIPopulationTargets(targets []AIPopulationTarget) ([]AIPopulationTarget, error) {
	if len(targets) == 0 {
		return []AIPopulationTarget{}, nil
	}
	seen := map[string]bool{}
	out := make([]AIPopulationTarget, 0, len(targets))
	total := 0
	for _, t := range targets {
		if !ai.ValidIdentity(t.Identity) {
			return nil, fmt.Errorf("%w: unknown identity %q", ErrInvalidRequest, t.Identity)
		}
		if !ai.ValidStyle(t.Style) {
			return nil, fmt.Errorf("%w: unknown style %q", ErrInvalidRequest, t.Style)
		}
		if t.Count < 0 {
			return nil, fmt.Errorf("%w: count must be non-negative", ErrInvalidRequest)
		}
		key := t.Identity + "|" + t.Style
		if seen[key] {
			return nil, fmt.Errorf("%w: duplicate target %s/%s", ErrInvalidRequest, t.Identity, t.Style)
		}
		seen[key] = true
		total += t.Count
		if total > maxAIPopulationTotal {
			return nil, fmt.Errorf("%w: total AI count exceeds %d", ErrInvalidRequest, maxAIPopulationTotal)
		}
		var cfg ai.Config
		if t.Config != nil {
			cfg = *t.Config
			if cfg.Version == "" {
				cfg.Version = "custom"
			}
		} else {
			var err error
			cfg, err = ai.DefaultConfig(t.Identity, t.Style)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
			}
		}
		if err := ai.ValidateConfig(t.Identity, cfg); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		cfgCopy := cfg
		t.Config = &cfgCopy
		out = append(out, t)
	}
	return out, nil
}

// GetAIPopulation returns the desired AI population config (version 0 when
// nothing has been configured yet).
func (s *Service) GetAIPopulation(ctx context.Context, marketID string) (AIPopulationState, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AIPopulationState{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.markets WHERE id=$1)`,
		uuidParam(marketID)).Scan(&exists); err != nil {
		return AIPopulationState{}, err
	}
	if !exists {
		return AIPopulationState{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
	}
	state := AIPopulationState{MarketID: marketID, Targets: []AIPopulationTarget{}}
	var targetsRaw []byte
	var updatedBy pgtype.Int8
	var updatedAt, appliedAt pgtype.Timestamptz
	err := s.Pool.QueryRow(ctx, `
		SELECT targets, version, applied_version, updated_by, updated_at, applied_at, note
		FROM market.ai_population_config WHERE market_id=$1`, uuidParam(marketID)).Scan(
		&targetsRaw, &state.Version, &state.AppliedVersion, &updatedBy, &updatedAt, &appliedAt, &state.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return AIPopulationState{}, err
	}
	if len(targetsRaw) > 0 {
		if err := json.Unmarshal(targetsRaw, &state.Targets); err != nil {
			return AIPopulationState{}, err
		}
	}
	if state.Targets == nil {
		state.Targets = []AIPopulationTarget{}
	}
	if updatedBy.Valid {
		v := updatedBy.Int64
		state.UpdatedBy = &v
	}
	state.UpdatedAt = tsPtr(updatedAt)
	state.AppliedAt = tsPtr(appliedAt)
	return state, nil
}

// PutAIPopulation stores desired targets with optimistic version locking. The
// change takes effect only at the next boundary (OpenMarket / AdvanceTradingDay).
func (s *Service) PutAIPopulation(ctx context.Context, marketID string, version int, targets []AIPopulationTarget, note string, actorUserID int64, requestID string) (AIPopulationState, error) {
	if _, err := UUIDString(marketID); err != nil {
		return AIPopulationState{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	normalized, err := normalizeAIPopulationTargets(targets)
	if err != nil {
		return AIPopulationState{}, err
	}
	if len(note) > 500 {
		return AIPopulationState{}, fmt.Errorf("%w: note too long", ErrInvalidRequest)
	}
	tx, err := beginTx(ctx, s.Pool)
	if err != nil {
		return AIPopulationState{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM market.markets WHERE id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AIPopulationState{}, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
		}
		return AIPopulationState{}, err
	}
	if status != "draft" && status != "preopen" && status != "trading" {
		return AIPopulationState{}, fmt.Errorf("%w: market status %s does not accept AI population changes", ErrMarketState, status)
	}
	current := 0
	err = tx.QueryRow(ctx, `SELECT version FROM market.ai_population_config WHERE market_id=$1 FOR UPDATE`,
		uuidParam(marketID)).Scan(&current)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return AIPopulationState{}, err
	}
	if version != current {
		return AIPopulationState{}, fmt.Errorf("%w: given=%d current=%d", ErrAIPopulationConflict, version, current)
	}
	newVersion := current + 1
	var actor any
	if actorUserID != 0 {
		actor = actorUserID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.ai_population_config (market_id, targets, version, updated_by, updated_at, note)
		VALUES ($1, $2, $3, $4, now(), $5)
		ON CONFLICT (market_id) DO UPDATE
		SET targets=EXCLUDED.targets, version=EXCLUDED.version, updated_by=EXCLUDED.updated_by,
		    updated_at=now(), note=EXCLUDED.note`,
		uuidParam(marketID), mustJSON(normalized), newVersion, actor, note); err != nil {
		return AIPopulationState{}, err
	}
	actorPtr := actorPtrFor(actorUserID)
	summary := make([]map[string]any, 0, len(normalized))
	for _, t := range normalized {
		summary = append(summary, map[string]any{
			"identity": t.Identity, "style": t.Style, "count": t.Count,
			"config_version": t.Config.Version,
		})
	}
	if err := insertAudit(ctx, tx, marketID, actorPtr, "AI_POPULATION_UPDATED", "market", marketID, requestID, "", map[string]any{
		"version": newVersion, "targets": summary, "note": note,
	}); err != nil {
		return AIPopulationState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AIPopulationState{}, err
	}
	return s.GetAIPopulation(ctx, marketID)
}

// ListAIParticipants returns all AI participant rows for admins.
func (s *Service) ListAIParticipants(ctx context.Context, marketID string) ([]AIParticipantView, error) {
	if _, err := UUIDString(marketID); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM market.markets WHERE id=$1)`,
		uuidParam(marketID)).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: market %s", ErrNotFound, marketID)
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT ap.id::text, ap.account_id::text, ap.name, ap.style, ap.identity, ap.status,
		       ap.seed, ap.config, ap.created_at, ap.retired_at
		FROM market.ai_participants ap
		WHERE ap.market_id=$1
		ORDER BY ap.name`, uuidParam(marketID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AIParticipantView{}
	for rows.Next() {
		var v AIParticipantView
		var cfg []byte
		var created time.Time
		var retired pgtype.Timestamptz
		if err := rows.Scan(&v.AIID, &v.AccountID, &v.Name, &v.Style, &v.Identity, &v.Status,
			&v.Seed, &cfg, &created, &retired); err != nil {
			return nil, err
		}
		v.Config = append(json.RawMessage(nil), cfg...)
		v.CreatedAt = formatTS(created)
		v.RetiredAt = tsPtr(retired)
		out = append(out, v)
	}
	return out, rows.Err()
}

type aiSymbolInfo struct {
	symbol      string
	floatShares int64
}

type aiApplyResult struct {
	Applied bool
	Created int
	Retired int
	Version int
}

// applyAIPopulationAtBoundaryTx reconciles desired targets against existing
// non-retired AI participants at a market boundary. New AI accounts are funded
// with GENESIS_FUNDING and (for makers) initial stock via INITIAL_ALLOCATION;
// reduced AI are retired while keeping funds and positions in the ledger.
func (s *Service) applyAIPopulationAtBoundaryTx(ctx context.Context, tx pgx.Tx, marketID, boundaryDate string, actorUserID int64, requestID string) (aiApplyResult, error) {
	var res aiApplyResult
	var targetsRaw []byte
	var version, appliedVersion int
	err := tx.QueryRow(ctx, `
		SELECT targets, version, applied_version FROM market.ai_population_config
		WHERE market_id=$1 FOR UPDATE`, uuidParam(marketID)).Scan(&targetsRaw, &version, &appliedVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	if version <= appliedVersion {
		return res, nil
	}
	var targets []AIPopulationTarget
	if err := json.Unmarshal(targetsRaw, &targets); err != nil {
		return res, fmt.Errorf("decode ai population targets: %w", err)
	}
	normalized, err := normalizeAIPopulationTargets(targets)
	if err != nil {
		return res, err
	}
	// Market symbols (ordered) for initial inventory and account ledger setup.
	symRows, err := tx.Query(ctx, `
		SELECT symbol, COALESCE(float_shares, 0)::bigint
		FROM market.market_symbols WHERE market_id=$1 ORDER BY symbol`, uuidParam(marketID))
	if err != nil {
		return res, err
	}
	var symbols []aiSymbolInfo
	for symRows.Next() {
		var si aiSymbolInfo
		if err := symRows.Scan(&si.symbol, &si.floatShares); err != nil {
			symRows.Close()
			return res, err
		}
		symbols = append(symbols, si)
	}
	symRows.Close()
	if err := symRows.Err(); err != nil {
		return res, err
	}
	type existingAI struct {
		aiID, accountID, name, style, identity, status string
		createdAt                                      time.Time
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, account_id::text, name, style, identity, status, created_at
		FROM market.ai_participants WHERE market_id=$1 ORDER BY created_at, id`, uuidParam(marketID))
	if err != nil {
		return res, err
	}
	var existing []existingAI
	for rows.Next() {
		var e existingAI
		if err := rows.Scan(&e.aiID, &e.accountID, &e.name, &e.style, &e.identity, &e.status, &e.createdAt); err != nil {
			rows.Close()
			return res, err
		}
		existing = append(existing, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	totalByPair := map[string]int{}
	liveByPair := map[string][]existingAI{}
	for _, e := range existing {
		key := e.identity + "|" + e.style
		totalByPair[key]++
		if e.status != "retired" {
			liveByPair[key] = append(liveByPair[key], e)
		}
	}
	actorPtr := actorPtrFor(actorUserID)
	for _, t := range normalized {
		key := t.Identity + "|" + t.Style
		live := liveByPair[key]
		if t.Count > len(live) {
			for i := 0; i < t.Count-len(live); i++ {
				idx := 0
				if totalByPair[key] > 0 {
					idx = totalByPair[key] + 1
				}
				name, err := domain.DisplayName(t.Identity, t.Style, idx)
				if err != nil {
					return res, err
				}
				totalByPair[key]++
				cfg := ai.Config{}
				if t.Config != nil {
					cfg = *t.Config
				}
				aiID, accountID, seed, inventory, err := createAIAccountTx(ctx, tx, marketID, boundaryDate, name, t.Identity, t.Style, cfg, symbols)
				if err != nil {
					return res, err
				}
				if err := insertAudit(ctx, tx, marketID, actorPtr, "AI_CREATED", "ai_participant", aiID, requestID, "", map[string]any{
					"ai_id": aiID, "account_id": accountID, "name": name, "identity": t.Identity,
					"style": t.Style, "config_version": cfg.Version, "seed": seed,
					"initial_capital_cents": cfg.InitialCapitalCents, "initial_inventory": inventory,
					"entry_trade_date": boundaryDate,
				}); err != nil {
					return res, err
				}
				res.Created++
			}
		} else if t.Count < len(live) {
			// Retire newest first so earlier participants keep their numbers.
			sort.SliceStable(live, func(i, j int) bool {
				if !live[i].createdAt.Equal(live[j].createdAt) {
					return live[i].createdAt.Before(live[j].createdAt)
				}
				return live[i].aiID < live[j].aiID
			})
			excess := len(live) - t.Count
			for i := len(live) - 1; i >= len(live)-excess; i-- {
				e := live[i]
				if err := retireAITx(ctx, tx, marketID, e.aiID, e.accountID, requestID); err != nil {
					return res, err
				}
				if err := insertAudit(ctx, tx, marketID, actorPtr, "AI_RETIRED", "ai_participant", e.aiID, requestID, "", map[string]any{
					"ai_id": e.aiID, "account_id": e.accountID, "name": e.name,
					"identity": e.identity, "style": e.style, "trade_date": boundaryDate,
				}); err != nil {
					return res, err
				}
				res.Retired++
			}
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.ai_population_config
		SET applied_version=$2, applied_at=now()
		WHERE market_id=$1`, uuidParam(marketID), version); err != nil {
		return res, err
	}
	if err := insertAudit(ctx, tx, marketID, actorPtr, "AI_POPULATION_APPLIED", "market", marketID, requestID, "", map[string]any{
		"version": version, "created": res.Created, "retired": res.Retired, "trade_date": boundaryDate,
	}); err != nil {
		return res, err
	}
	res.Applied = true
	res.Version = version
	return res, nil
}

func createAIAccountTx(ctx context.Context, tx pgx.Tx, marketID, boundaryDate, name, identity, style string, cfg ai.Config, symbols []aiSymbolInfo) (aiID, accountID string, seed int64, inventory map[string]int64, err error) {
	if err := ai.ValidateConfig(identity, cfg); err != nil {
		return "", "", 0, nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	aiID = NewUUID()
	accountID = NewUUID()
	seed = ai.BaseSeed(marketID, aiID)
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.accounts (id, market_id, owner_type, owner_id, user_id, display_name, status,
			risk_tier, entry_trade_date, initial_capital)
		VALUES ($1, $2, 'ai', $3, NULL, $4, 'active', $5, $6, $7)`,
		uuidParam(accountID), uuidParam(marketID), aiID, name, identity,
		pgDateParam(boundaryDate), cfg.InitialCapitalCents); err != nil {
		return "", "", 0, nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO market.ai_participants (id, market_id, account_id, name, style, identity, config, seed, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active')`,
		uuidParam(aiID), uuidParam(marketID), uuidParam(accountID), name, style, identity,
		mustJSON(cfg), seed); err != nil {
		return "", "", 0, nil, err
	}
	if err := ensureSystemAccounts(ctx, tx, marketID); err != nil {
		return "", "", 0, nil, err
	}
	symbolNames := make([]string, 0, len(symbols))
	floatBySymbol := make(map[string]int64, len(symbols))
	for _, s := range symbols {
		symbolNames = append(symbolNames, s.symbol)
		floatBySymbol[s.symbol] = s.floatShares
	}
	for sym := range cfg.InitialInventory {
		if _, ok := floatBySymbol[sym]; !ok {
			return "", "", 0, nil, fmt.Errorf("%w: initial_inventory symbol %s is not in market", ErrInvalidRequest, sym)
		}
	}
	cashID, stockIDs, err := ensureParticipantLedgerAccounts(ctx, tx, marketID, accountID, symbolNames...)
	if err != nil {
		return "", "", 0, nil, err
	}
	// GENESIS_FUNDING: system cash issuer -> participant cash available.
	issuerID := cashIssuerLedgerID(marketID)
	accounts, err := lockLedgerAccounts(ctx, tx, []string{issuerID, cashID})
	if err != nil {
		return "", "", 0, nil, err
	}
	if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
		ID: DeterministicUUID("market:"+marketID+":ai_genesis", aiID), MarketID: marketID,
		Type: domain.TxGenesisFunding, RefType: "funding", RefID: accountID,
		IdempotencyKey: "genesis:" + accountID,
		Entries: []ledgerEntryInput{
			{LedgerAccountID: issuerID, Bucket: domain.BucketAvailable, Delta: -cfg.InitialCapitalCents},
			{LedgerAccountID: cashID, Bucket: domain.BucketAvailable, Delta: cfg.InitialCapitalCents},
		},
	}); err != nil {
		return "", "", 0, nil, err
	}
	// INITIAL_ALLOCATION for market maker initial inventory (explicit ledger
	// issuance + sellable lot; never a balance UPDATE).
	inventory = map[string]int64{}
	if cfg.Maker != nil {
		sortedSymbols := make([]string, len(symbolNames))
		copy(sortedSymbols, symbolNames)
		sort.Strings(sortedSymbols)
		for _, sym := range sortedSymbols {
			qty := ai.InitialInventoryShares(cfg, sym, floatBySymbol[sym])
			if qty <= 0 {
				continue
			}
			if qty%domain.LotSize != 0 {
				return "", "", 0, nil, fmt.Errorf("AI initial inventory %s=%d must be whole lots", sym, qty)
			}
			secIssuer, err := ensureSecuritiesIssuer(ctx, tx, marketID, sym)
			if err != nil {
				return "", "", 0, nil, err
			}
			stockID := stockIDs[sym]
			accounts, err := lockLedgerAccounts(ctx, tx, []string{secIssuer, stockID})
			if err != nil {
				return "", "", 0, nil, err
			}
			if err := postLedgerTx(ctx, tx, accounts, ledgerTxInput{
				ID: DeterministicUUID("market:"+marketID+":ai_inventory", accountID+":"+sym), MarketID: marketID,
				Type: domain.TxInitialAllocation, RefType: "allocation", RefID: accountID,
				IdempotencyKey: "ai_inventory:" + accountID + ":" + sym,
				Entries: []ledgerEntryInput{
					{LedgerAccountID: secIssuer, Bucket: domain.BucketAvailable, Delta: -qty},
					{LedgerAccountID: stockID, Bucket: domain.BucketAvailable, Delta: qty},
				},
			}); err != nil {
				return "", "", 0, nil, err
			}
			lotID := DeterministicUUID("market:"+marketID+":lot", "ai:"+accountID+":"+sym)
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.position_lots (id, market_id, account_id, symbol, buy_date, sellable_date,
					qty, remaining_qty, frozen_qty, cost_price, cost_fees, cost_basis_remaining, realized_pnl, unlocked_qty)
				VALUES ($1, $2, $3, $4, $5, $5, $6, $6, 0, 0, 0, 0, 0, $6)`,
				uuidParam(lotID), uuidParam(marketID), uuidParam(accountID), sym,
				pgDateParam(boundaryDate), qty); err != nil {
				return "", "", 0, nil, err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO market.positions (account_id, symbol, market_id, total_qty, available_qty, frozen_qty, locked_qty, version)
				VALUES ($1, $2, $3, $4, $4, 0, 0, 0)
				ON CONFLICT (account_id, symbol) DO UPDATE
				SET total_qty = market.positions.total_qty + EXCLUDED.total_qty,
				    available_qty = market.positions.available_qty + EXCLUDED.available_qty,
				    version = market.positions.version + 1, updated_at = now()`,
				uuidParam(accountID), sym, uuidParam(marketID), qty); err != nil {
				return "", "", 0, nil, err
			}
			inventory[sym] = qty
		}
	}
	return aiID, accountID, seed, inventory, nil
}

// retireAITx marks an AI retired, cancelling any still-active orders while
// leaving its ledger balances / positions untouched.
func retireAITx(ctx context.Context, tx pgx.Tx, marketID, aiID, accountID, requestID string) error {
	rows, err := tx.Query(ctx, `
		SELECT id::text, shard_id, status FROM market.orders
		WHERE market_id=$1 AND account_id=$2 AND status IN ('QUEUED','OPEN','PARTIALLY_FILLED')
		ORDER BY id FOR UPDATE`, uuidParam(marketID), uuidParam(accountID))
	if err != nil {
		return err
	}
	type openOrder struct {
		id, status string
		shardID    int
	}
	var open []openOrder
	for rows.Next() {
		var o openOrder
		if err := rows.Scan(&o.id, &o.shardID, &o.status); err != nil {
			rows.Close()
			return err
		}
		open = append(open, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range open {
		if _, err := tx.Exec(ctx, `
			UPDATE market.orders SET status='PENDING_CANCEL', updated_at=now(), version=version+1
			WHERE id=$1`, uuidParam(o.id)); err != nil {
			return err
		}
		var nextSeq int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(seq), 0) + 1 FROM market.order_events WHERE order_id=$1`,
			uuidParam(o.id)).Scan(&nextSeq); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO market.order_events (order_id, seq, event_type, from_status, to_status, payload)
			VALUES ($1, $2, 'CANCEL_REQUEST', $3, 'PENDING_CANCEL', $4)`,
			uuidParam(o.id), nextSeq, o.status, mustJSON(map[string]any{"reason": "ai_retired"})); err != nil {
			return err
		}
		if err := enqueueEngineCommandTx(ctx, tx, marketID, o.shardID, engine.Command{
			Type: engine.CommandCancelOrder, OrderID: o.id,
		}); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.ai_participants SET status='retired', retired_at=now()
		WHERE id=$1 AND market_id=$2`, uuidParam(aiID), uuidParam(marketID)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE market.accounts SET status='retired', retired_at=now()
		WHERE id=$1 AND market_id=$2`, uuidParam(accountID), uuidParam(marketID)); err != nil {
		return err
	}
	return nil
}
