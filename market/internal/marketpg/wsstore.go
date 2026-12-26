package marketpg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OutboxRow is one pending business dirty notification.
type OutboxRow struct {
	ID        int64
	MarketID  string
	Topic     string
	Symbol    string
	AccountID string
}

// PendingOutbox returns up to limit unrelayed outbox rows in id order.
func PendingOutbox(ctx context.Context, pool *pgxpool.Pool, limit int) ([]OutboxRow, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := pool.Query(ctx, `
		SELECT id, market_id::text, topic, symbol, COALESCE(account_id::text, '')
		FROM market.outbox_events
		WHERE relayed_at IS NULL
		ORDER BY id
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var r OutboxRow
		if err := rows.Scan(&r.ID, &r.MarketID, &r.Topic, &r.Symbol, &r.AccountID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkOutboxRelayedTx marks outbox rows as processed (messages are durably in
// ws_messages in the same transaction).
func MarkOutboxRelayedTx(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		UPDATE market.outbox_events SET relayed_at=now()
		WHERE id = ANY($1) AND relayed_at IS NULL`, ids)
	return err
}

func CleanupOutbox(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		DELETE FROM market.outbox_events
		WHERE relayed_at IS NOT NULL AND relayed_at < now() - interval '1 hour'`)
	return err
}

// WSInterest is one API instance channel interest row.
type WSInterest struct {
	InstanceID string
	ChannelKey string
	MarketID   string
	AccountID  string
	Channel    string
}

func UpsertWSInterest(ctx context.Context, pool *pgxpool.Pool, instanceID string, spec MarketChannelRef, ttl time.Duration) error {
	ttlMS := ttl.Milliseconds()
	if ttlMS <= 0 {
		ttlMS = 15000
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO market.ws_channel_interests (instance_id, channel_key, market_id, account_id, channel, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + ($6 * interval '1 millisecond'))
		ON CONFLICT (instance_id, channel_key) DO UPDATE
		SET market_id=EXCLUDED.market_id, account_id=EXCLUDED.account_id,
		    channel=EXCLUDED.channel, expires_at=EXCLUDED.expires_at`,
		instanceID, spec.ChannelKey, uuidParam(spec.MarketID), spec.AccountID, spec.Channel, ttlMS)
	return err
}

// MarketChannelRef identifies one channel row for interests.
type MarketChannelRef struct {
	ChannelKey string
	MarketID   string
	AccountID  string
	Channel    string
}

func DeleteWSInterest(ctx context.Context, pool *pgxpool.Pool, instanceID, channelKey string) error {
	_, err := pool.Exec(ctx, `
		DELETE FROM market.ws_channel_interests
		WHERE instance_id=$1 AND channel_key=$2`, instanceID, channelKey)
	return err
}

func RenewWSInterests(ctx context.Context, pool *pgxpool.Pool, instanceID string, channelKeys []string, ttl time.Duration) error {
	if len(channelKeys) == 0 {
		return nil
	}
	ttlMS := ttl.Milliseconds()
	if ttlMS <= 0 {
		ttlMS = 15000
	}
	_, err := pool.Exec(ctx, `
		UPDATE market.ws_channel_interests
		SET expires_at = now() + ($3 * interval '1 millisecond')
		WHERE instance_id=$1 AND channel_key = ANY($2)`, instanceID, channelKeys, ttlMS)
	return err
}

// ActiveWSInterests returns distinct active channels across API instances.
func ActiveWSInterests(ctx context.Context, pool *pgxpool.Pool) ([]MarketChannelRef, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT channel_key, market_id::text, account_id, channel
		FROM market.ws_channel_interests
		WHERE expires_at > now()
		ORDER BY channel_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MarketChannelRef
	for rows.Next() {
		var r MarketChannelRef
		if err := rows.Scan(&r.ChannelKey, &r.MarketID, &r.AccountID, &r.Channel); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func CleanupWSInterests(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		DELETE FROM market.ws_channel_interests WHERE expires_at < now() - interval '1 hour'`)
	return err
}

// CleanupWSMessages deletes old published messages for inactive channels.
func CleanupWSMessages(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		DELETE FROM market.ws_messages
		WHERE published_at IS NOT NULL AND created_at < now() - interval '24 hours'`)
	return err
}

// WSMessageRow is one persisted WS message (history / publish outbox).
type WSMessageRow struct {
	ID          int64
	MarketID    string
	ChannelKey  string
	Channel     string
	Seq         int64
	Type        string // snapshot | delta
	Data        []byte
	CreatedAt   time.Time
	PublishedAt *time.Time
	Attempts    int
	LastError   string
}

// WSChannelSeq returns the persisted seq for a channel (0 when absent).
func WSChannelSeq(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, channelKey string) (int64, error) {
	var seq int64
	err := q.QueryRow(ctx, `
		SELECT seq FROM market.ws_channel_state WHERE channel_key=$1`, channelKey).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return seq, nil
}

// NextWSChannelSeqTx atomically increments (or initializes) a channel's
// persistent seq and returns the new value.
func NextWSChannelSeqTx(ctx context.Context, tx pgx.Tx, ref MarketChannelRef) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `
		INSERT INTO market.ws_channel_state (channel_key, market_id, account_id, channel, seq, updated_at)
		VALUES ($1, $2, $3, $4, 1, now())
		ON CONFLICT (channel_key) DO UPDATE
		SET seq = market.ws_channel_state.seq + 1, updated_at = now()
		RETURNING seq`,
		ref.ChannelKey, uuidParam(ref.MarketID), ref.AccountID, ref.Channel).Scan(&seq)
	return seq, err
}

// InsertWSMessageTx inserts one WS message row. Snapshots are stored with
// published_at set (not broadcast); deltas stay unpublished until NATS ack.
func InsertWSMessageTx(ctx context.Context, tx pgx.Tx, marketID string, ref MarketChannelRef, seq int64, msgType string, data []byte, published bool) (int64, time.Time, error) {
	if msgType != "snapshot" && msgType != "delta" {
		return 0, time.Time{}, fmt.Errorf("%w: invalid ws message type %q", ErrInvalidRequest, msgType)
	}
	var id int64
	var createdAt time.Time
	err := tx.QueryRow(ctx, `
		INSERT INTO market.ws_messages (market_id, channel_key, channel, seq, type, data, published_at)
		VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $7::boolean THEN now() ELSE NULL END)
		RETURNING id, created_at`,
		uuidParam(marketID), ref.ChannelKey, ref.Channel, seq, msgType, data, published).Scan(&id, &createdAt)
	return id, createdAt, err
}

// TrimWSChannelHistoryTx deletes old published messages beyond keep per
// channel; unpublished deltas are never deleted.
func TrimWSChannelHistoryTx(ctx context.Context, tx pgx.Tx, channelKey string, newSeq int64, keep int) error {
	if keep <= 0 {
		keep = 256
	}
	cutoff := newSeq - int64(keep)
	if cutoff <= 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM market.ws_messages
		WHERE channel_key=$1 AND seq <= $2 AND published_at IS NOT NULL`, channelKey, cutoff)
	return err
}

// WSHistoryBounds returns the oldest retained seq of a channel (0 when none).
func WSHistoryBounds(ctx context.Context, pool *pgxpool.Pool, channelKey string) (int64, error) {
	var oldest int64
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(MIN(seq), 0) FROM market.ws_messages WHERE channel_key=$1`, channelKey).Scan(&oldest); err != nil {
		return 0, err
	}
	return oldest, nil
}

// ReadWSMessagesRange returns messages for a channel with from < seq <= to in
// seq order.
func ReadWSMessagesRange(ctx context.Context, pool *pgxpool.Pool, channelKey string, from, to int64) ([]WSMessageRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, market_id::text, channel_key, channel, seq, type, data, created_at, attempts, last_error
		FROM market.ws_messages
		WHERE channel_key=$1 AND seq > $2 AND seq <= $3
		ORDER BY seq`, channelKey, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WSMessageRow
	for rows.Next() {
		var m WSMessageRow
		if err := rows.Scan(&m.ID, &m.MarketID, &m.ChannelKey, &m.Channel, &m.Seq, &m.Type, &m.Data, &m.CreatedAt, &m.Attempts, &m.LastError); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PendingWSMessages returns unpublished delta messages in id order.
func PendingWSMessages(ctx context.Context, pool *pgxpool.Pool, limit int) ([]WSMessageRow, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := pool.Query(ctx, `
		SELECT id, market_id::text, channel_key, channel, seq, type, data, created_at, attempts, last_error
		FROM market.ws_messages
		WHERE published_at IS NULL
		ORDER BY id
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WSMessageRow
	for rows.Next() {
		var m WSMessageRow
		if err := rows.Scan(&m.ID, &m.MarketID, &m.ChannelKey, &m.Channel, &m.Seq, &m.Type, &m.Data, &m.CreatedAt, &m.Attempts, &m.LastError); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func MarkWSMessagePublished(ctx context.Context, pool *pgxpool.Pool, id int64) error {
	_, err := pool.Exec(ctx, `
		UPDATE market.ws_messages
		SET published_at=now(), attempts=attempts+1, last_error=''
		WHERE id=$1`, id)
	return err
}

func RecordWSMessagePublishFailure(ctx context.Context, pool *pgxpool.Pool, id int64, errMsg string) error {
	if len(errMsg) > 500 {
		errMsg = errMsg[:500]
	}
	_, err := pool.Exec(ctx, `
		UPDATE market.ws_messages
		SET attempts=attempts+1, last_error=$2
		WHERE id=$1`, id, errMsg)
	return err
}
