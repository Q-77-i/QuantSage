package engine

import (
	"sort"

	"quantsage/market/internal/domain"
)

// priceLevel is a FIFO queue of resting orders at one price.
type priceLevel struct {
	price int64
	head  *bookNode
	tail  *bookNode
}

type bookNode struct {
	order *engineOrder
	prev  *bookNode
	next  *bookNode
	level *priceLevel
}

// sideBook stores one side of the book. prices is kept ascending; best bid is
// the last price, best ask is the first price.
type sideBook struct {
	levels map[int64]*priceLevel
	prices []int64
	isBid  bool
}

func newSideBook(isBid bool) sideBook {
	return sideBook{levels: make(map[int64]*priceLevel), isBid: isBid}
}

func (s *sideBook) addPrice(price int64) {
	idx := sort.Search(len(s.prices), func(i int) bool { return s.prices[i] >= price })
	if idx < len(s.prices) && s.prices[idx] == price {
		return
	}
	s.prices = append(s.prices, 0)
	copy(s.prices[idx+1:], s.prices[idx:])
	s.prices[idx] = price
}

func (s *sideBook) removePrice(price int64) {
	idx := sort.Search(len(s.prices), func(i int) bool { return s.prices[i] >= price })
	if idx < len(s.prices) && s.prices[idx] == price {
		copy(s.prices[idx:], s.prices[idx+1:])
		s.prices = s.prices[:len(s.prices)-1]
	}
}

func (s *sideBook) bestPrice() (int64, bool) {
	if len(s.prices) == 0 {
		return 0, false
	}
	if s.isBid {
		return s.prices[len(s.prices)-1], true
	}
	return s.prices[0], true
}

func (s *sideBook) appendNode(level *priceLevel, order *engineOrder) *bookNode {
	node := &bookNode{order: order, level: level}
	if level.tail == nil {
		level.head = node
		level.tail = node
	} else {
		level.tail.next = node
		node.prev = level.tail
		level.tail = node
	}
	return node
}

func (s *sideBook) removeNode(node *bookNode) {
	level := node.level
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		level.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		level.tail = node.prev
	}
	node.prev = nil
	node.next = nil
	node.level = nil
	if level.head == nil {
		delete(s.levels, level.price)
		s.removePrice(level.price)
	}
}

// orderBook is one symbol's two-sided book with an order-ID index for O(1)
// cancellation. Queue order is strictly insertion order; callers insert in
// arrival (PrioritySeq) order so time priority is preserved across snapshots.
type orderBook struct {
	symbol string
	bids   sideBook
	asks   sideBook
	nodes  map[string]*bookNode
}

func newOrderBook(symbol string) *orderBook {
	return &orderBook{
		symbol: symbol,
		bids:   newSideBook(true),
		asks:   newSideBook(false),
		nodes:  make(map[string]*bookNode),
	}
}

func (b *orderBook) side(side domain.Side) *sideBook {
	if side == domain.SideBuy {
		return &b.bids
	}
	return &b.asks
}

func (b *orderBook) insert(order *engineOrder) {
	sb := b.side(order.Side)
	level := sb.levels[order.PriceCents]
	if level == nil {
		level = &priceLevel{price: order.PriceCents}
		sb.levels[order.PriceCents] = level
		sb.addPrice(order.PriceCents)
	}
	b.nodes[order.ID] = sb.appendNode(level, order)
}

func (b *orderBook) remove(orderID string) bool {
	node, ok := b.nodes[orderID]
	if !ok {
		return false
	}
	sb := b.side(node.order.Side)
	sb.removeNode(node)
	delete(b.nodes, orderID)
	return true
}

func (b *orderBook) empty() bool {
	return len(b.nodes) == 0
}

// allOrders walks both sides deterministically (bids high→low, asks low→high,
// FIFO within each level).
func (b *orderBook) allOrders() []*engineOrder {
	out := make([]*engineOrder, 0, len(b.nodes))
	for i := len(b.bids.prices) - 1; i >= 0; i-- {
		level := b.bids.levels[b.bids.prices[i]]
		for n := level.head; n != nil; n = n.next {
			out = append(out, n.order)
		}
	}
	for _, price := range b.asks.prices {
		level := b.asks.levels[price]
		for n := level.head; n != nil; n = n.next {
			out = append(out, n.order)
		}
	}
	return out
}
