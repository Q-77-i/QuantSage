package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"quantsage/market/internal/domain"
)

const snapshotSchemaVersion = 1

type snapshotOrder struct {
	ID            string             `json:"id"`
	AccountID     string             `json:"account_id"`
	Symbol        string             `json:"symbol"`
	Side          domain.Side        `json:"side"`
	Type          domain.OrderType   `json:"type"`
	TIF           domain.TIF         `json:"tif"`
	PriceCents    int64              `json:"price_cents,omitempty"`
	Qty           int64              `json:"qty"`
	FilledQty     int64              `json:"filled_qty,omitempty"`
	RemainingQty  int64              `json:"remaining_qty"`
	Status        domain.OrderStatus `json:"status"`
	RejectCode    domain.RejectCode  `json:"reject_code,omitempty"`
	TradeDate     domain.Date        `json:"trade_date"`
	EngineSeq     int64              `json:"engine_seq"`
	ClientOrderID string             `json:"client_order_id,omitempty"`
	PrioritySeq   int64              `json:"priority_seq"`
}

type snapshot struct {
	SchemaVersion int             `json:"schema_version"`
	TradeDate     domain.Date     `json:"trade_date"`
	Phase         Phase           `json:"phase"`
	Seq           int64           `json:"seq"`
	Symbols       []*symbolState  `json:"symbols"`
	Orders        []snapshotOrder `json:"orders"`
}

func toSnapshotOrder(o *engineOrder) snapshotOrder {
	return snapshotOrder{
		ID: o.ID, AccountID: o.AccountID, Symbol: o.Symbol,
		Side: o.Side, Type: o.Type, TIF: o.TIF,
		PriceCents: o.PriceCents, Qty: o.Qty, FilledQty: o.FilledQty,
		RemainingQty: o.RemainingQty, Status: o.Status, RejectCode: o.RejectCode,
		TradeDate: o.TradeDate, EngineSeq: o.EngineSeq,
		ClientOrderID: o.ClientOrderID, PrioritySeq: o.PrioritySeq,
	}
}

func fromSnapshotOrder(so snapshotOrder) *engineOrder {
	return &engineOrder{
		Order: domain.Order{
			ID: so.ID, AccountID: so.AccountID, Symbol: so.Symbol,
			Side: so.Side, Type: so.Type, TIF: so.TIF,
			PriceCents: so.PriceCents, Qty: so.Qty, FilledQty: so.FilledQty,
			RemainingQty: so.RemainingQty, Status: so.Status, RejectCode: so.RejectCode,
			TradeDate: so.TradeDate, EngineSeq: so.EngineSeq,
			ClientOrderID: so.ClientOrderID,
		},
		PrioritySeq: so.PrioritySeq,
	}
}

// Snapshot returns the canonical JSON snapshot of engine state. It is
// deterministic: symbols are sorted by code, orders by priority_seq, and no
// Go map is serialized.
func (e *Engine) Snapshot() ([]byte, error) {
	snap := snapshot{
		SchemaVersion: snapshotSchemaVersion,
		TradeDate:     e.tradeDate,
		Phase:         e.phase,
		Seq:           e.seq,
		Symbols:       make([]*symbolState, 0, len(e.symbolOrder)),
		Orders:        make([]snapshotOrder, 0, len(e.orderIDs)),
	}
	symbols := append([]string(nil), e.symbolOrder...)
	sort.Strings(symbols)
	for _, symbol := range symbols {
		s := e.symbols[symbol]
		if s == nil {
			return nil, fmt.Errorf("missing symbol state for %s", symbol)
		}
		copied := *s
		snap.Symbols = append(snap.Symbols, &copied)
	}
	orders := make([]*engineOrder, 0, len(e.orderIDs))
	for _, id := range e.orderIDs {
		o := e.orders[id]
		if o == nil {
			return nil, fmt.Errorf("missing order %s", id)
		}
		orders = append(orders, o)
	}
	sort.Slice(orders, func(i, j int) bool { return orders[i].PrioritySeq < orders[j].PrioritySeq })
	for _, o := range orders {
		snap.Orders = append(snap.Orders, toSnapshotOrder(o))
	}
	return json.Marshal(snap)
}

// StateHash returns SHA-256 of the canonical snapshot bytes.
func (e *Engine) StateHash() (string, error) {
	data, err := e.Snapshot()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// RestoreSnapshot rebuilds an engine from canonical snapshot bytes (without
// the journal). The restored engine's Snapshot bytes equal the input bytes.
func RestoreSnapshot(data []byte) (*Engine, error) {
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if snap.SchemaVersion != snapshotSchemaVersion {
		return nil, fmt.Errorf("unsupported snapshot schema version %d", snap.SchemaVersion)
	}
	if snap.TradeDate == "" {
		return nil, fmt.Errorf("snapshot trade date is required")
	}
	if !snap.Phase.Valid() {
		return nil, fmt.Errorf("snapshot has invalid phase %q", snap.Phase)
	}
	if snap.Seq < 0 {
		return nil, fmt.Errorf("snapshot seq must be non-negative")
	}
	e := &Engine{
		tradeDate:  snap.TradeDate,
		phase:      snap.Phase,
		seq:        snap.Seq,
		symbols:    make(map[string]*symbolState, len(snap.Symbols)),
		books:      make(map[string]*orderBook, len(snap.Symbols)),
		orders:     make(map[string]*engineOrder, len(snap.Orders)),
		clientKeys: make(map[string]string),
	}
	for _, s := range snap.Symbols {
		if s == nil {
			return nil, fmt.Errorf("snapshot contains nil symbol")
		}
		if _, exists := e.symbols[s.Symbol]; exists {
			return nil, fmt.Errorf("snapshot has duplicate symbol %s", s.Symbol)
		}
		if err := validateSymbolState(s); err != nil {
			return nil, fmt.Errorf("invalid symbol state in snapshot: %w", err)
		}
		copied := *s
		e.symbols[copied.Symbol] = &copied
		e.symbolOrder = append(e.symbolOrder, copied.Symbol)
		e.books[copied.Symbol] = newOrderBook(copied.Symbol)
	}
	sort.Strings(e.symbolOrder)
	orders := make([]*engineOrder, 0, len(snap.Orders))
	seenPriority := make(map[int64]bool, len(snap.Orders))
	for _, so := range snap.Orders {
		o := fromSnapshotOrder(so)
		if o.ID == "" {
			return nil, fmt.Errorf("snapshot order is missing id")
		}
		if _, exists := e.orders[o.ID]; exists {
			return nil, fmt.Errorf("snapshot has duplicate order id %s", o.ID)
		}
		if o.PrioritySeq <= 0 || seenPriority[o.PrioritySeq] {
			return nil, fmt.Errorf("snapshot order %s has invalid or duplicate priority_seq %d", o.ID, o.PrioritySeq)
		}
		seenPriority[o.PrioritySeq] = true
		if err := domain.ValidateOrderFields(&o.Order); err != nil {
			return nil, fmt.Errorf("snapshot order %s invalid: %w", o.ID, err)
		}
		if o.TradeDate != e.tradeDate {
			return nil, fmt.Errorf("snapshot order %s trade date mismatch", o.ID)
		}
		if _, ok := e.symbols[o.Symbol]; !ok && !o.Status.IsTerminal() {
			return nil, fmt.Errorf("snapshot order %s references unknown symbol %s", o.ID, o.Symbol)
		}
		if o.ClientOrderID != "" {
			key := clientKey(o.AccountID, o.ClientOrderID)
			if _, exists := e.clientKeys[key]; exists {
				return nil, fmt.Errorf("snapshot has duplicate client order key for %s", o.ID)
			}
			e.clientKeys[key] = o.ID
		}
		e.orders[o.ID] = o
		orders = append(orders, o)
	}
	sort.Slice(orders, func(i, j int) bool { return orders[i].PrioritySeq < orders[j].PrioritySeq })
	for _, o := range orders {
		e.orderIDs = append(e.orderIDs, o.ID)
		if o.active() {
			e.addToBook(o)
		} else if !o.Status.IsTerminal() {
			return nil, fmt.Errorf("snapshot order %s has non-terminal status %s", o.ID, o.Status)
		}
	}
	if err := e.CheckInvariants(); err != nil {
		return nil, fmt.Errorf("restored snapshot invariants: %w", err)
	}
	return e, nil
}

// ReplayEntries feeds journal entries into an engine (fresh or restored),
// verifying seq continuity and that re-execution reproduces the recorded
// outputs exactly.
func ReplayEntries(e *Engine, entries []JournalEntry) error {
	for _, entry := range entries {
		if entry.Seq != e.seq+1 {
			return fmt.Errorf("journal seq %d does not follow engine seq %d", entry.Seq, e.seq)
		}
		got, err := e.ProcessCommand(entry.Command)
		if err != nil {
			return fmt.Errorf("replay seq %d: %w", entry.Seq, err)
		}
		if !reflect.DeepEqual(got, entry.Result) {
			return fmt.Errorf("replay output mismatch at seq %d", entry.Seq)
		}
	}
	return nil
}

// Replay builds a fresh engine from config and replays all journal entries.
func Replay(config Config, entries []JournalEntry) (*Engine, error) {
	e, err := NewEngine(config)
	if err != nil {
		return nil, err
	}
	if err := ReplayEntries(e, entries); err != nil {
		return nil, err
	}
	return e, nil
}
