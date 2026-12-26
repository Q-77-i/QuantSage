// Package wsbus holds the NATS JetStream subject / wire conventions shared by
// the Outbox Relay role and the API's NATS-mode WebSocket frontend (S4b).
package wsbus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	StreamName         = "MARKET_WS"
	SubjectPrefix      = "market.ws.v1"
	StreamSubjects     = SubjectPrefix + ".>"
	ControlSubject     = "market.ws.control"
	BroadcastSubject   = "market.ws.ctl.v1"
	StreamMaxMsgs      = int64(1_000_000)
	StreamMaxBytes     = int64(256 << 20)
	StreamMaxAge       = time.Hour
	StreamDuplicates   = time.Hour
	MsgIDPrefix        = "ws-"
	DefaultMaxInFlight = 512
)

// Message is the WS envelope wire shape (unchanged from S1d).
type Message struct {
	Type    string          `json:"type"`
	Channel string          `json:"channel"`
	Seq     int64           `json:"seq"`
	Ts      string          `json:"ts"`
	Data    json.RawMessage `json:"data"`
}

// NewMessage builds a wire message from raw JSON data.
func NewMessage(typ, channel string, seq int64, ts string, data []byte) Message {
	if len(data) == 0 {
		data = []byte("null")
	}
	return Message{Type: typ, Channel: channel, Seq: seq, Ts: ts, Data: json.RawMessage(data)}
}

// Envelope is the NATS JetStream payload for a broadcast WS delta.
type Envelope struct {
	MarketID   string          `json:"market_id"`
	ChannelKey string          `json:"channel_key"`
	Message    json.RawMessage `json:"message"`
}

// ControlRequest is sent by an API instance to the relay leader.
type ControlRequest struct {
	Op         string `json:"op"` // prepare | resync
	InstanceID string `json:"instance_id,omitempty"`
	MarketID   string `json:"market_id"`
	AccountID  string `json:"account_id,omitempty"`
	Channel    string `json:"channel"`
	LastSeq    *int64 `json:"last_seq,omitempty"`
}

// ControlResponse is the relay leader's reply.
type ControlResponse struct {
	Mode         string   `json:"mode"` // snapshot | replay | resync_required | error
	Message      *Message `json:"message,omitempty"`
	From         *int64   `json:"from,omitempty"`
	To           *int64   `json:"to,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Seq          int64    `json:"seq,omitempty"`
	Code         string   `json:"code,omitempty"`
	ErrorMessage string   `json:"error_message,omitempty"`
}

// Broadcast is published on BroadcastSubject when relay leadership changes.
type Broadcast struct {
	Type     string `json:"type"` // resync_all
	LeaderID string `json:"leader_id"`
	Ts       string `json:"ts"`
}

// FormatTime formats a timestamp as the WS ISO-8601 millisecond UTC string.
func FormatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// Now returns the current time in the WS wire format.
func Now() string { return FormatTime(time.Now()) }

// SubjectForMarket returns the delta subject for a market.
func SubjectForMarket(marketID string) string {
	return SubjectPrefix + "." + marketID
}

// Connect opens a NATS connection with reconnect enabled.
func Connect(url, name string) (*nats.Conn, error) {
	opts := []nats.Option{
		nats.Name(name),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(200 * time.Millisecond),
		nats.Timeout(5 * time.Second),
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return nil, err
	}
	return nc, nil
}

// StreamConfig is the MARKET_WS JetStream stream configuration.
func StreamConfig() *nats.StreamConfig {
	return &nats.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{StreamSubjects},
		Storage:    nats.FileStorage,
		Retention:  nats.LimitsPolicy,
		MaxMsgs:    StreamMaxMsgs,
		MaxBytes:   StreamMaxBytes,
		MaxAge:     StreamMaxAge,
		Duplicates: StreamDuplicates,
	}
}

// EnsureStream creates the MARKET_WS stream when absent (idempotent).
func EnsureStream(js nats.JetStreamContext) error {
	if _, err := js.StreamInfo(StreamName); err == nil {
		return nil
	}
	if _, err := js.AddStream(StreamConfig()); err != nil {
		// A concurrent creator may have won the race.
		if _, infoErr := js.StreamInfo(StreamName); infoErr == nil {
			return nil
		}
		return err
	}
	return nil
}

// RequestControl sends a control request to the relay leader.
func RequestControl(nc *nats.Conn, req ControlRequest, timeout time.Duration) (*ControlResponse, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	msg, err := nc.RequestWithContext(ctx, ControlSubject, body)
	if err != nil {
		return nil, err
	}
	var resp ControlResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return nil, fmt.Errorf("decode control response: %w", err)
	}
	return &resp, nil
}
