package marketpg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Outbox dirty topics (SPEC §5.14).
const (
	OutboxTopicMarket  = "market"
	OutboxTopicSymbol  = "symbol"
	OutboxTopicAccount = "account"
)

// emitOutboxTx appends one WS dirty notification row in the caller's business
// transaction. A rolled-back transaction leaves no outbox row.
func emitOutboxTx(ctx context.Context, tx pgx.Tx, marketID, topic, symbol, accountID string) error {
	if _, err := UUIDString(marketID); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var account any
	if accountID != "" {
		if _, err := UUIDString(accountID); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		account = uuidParam(accountID)
	}
	switch topic {
	case OutboxTopicMarket, OutboxTopicSymbol, OutboxTopicAccount:
	default:
		return fmt.Errorf("%w: invalid outbox topic %q", ErrInvalidRequest, topic)
	}
	if topic != OutboxTopicSymbol {
		symbol = ""
	}
	if topic != OutboxTopicAccount {
		account = nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO market.outbox_events (market_id, topic, symbol, account_id)
		VALUES ($1, $2, $3, $4)`,
		uuidParam(marketID), topic, symbol, account)
	return err
}
