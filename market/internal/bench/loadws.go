package bench

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type loadWSOptions struct {
	seedFile         string
	baseURL          string
	scenario         string
	tier             string
	tierIndex        int
	runID            string
	conns            int
	channels         string
	symbols          int
	duration         time.Duration
	out              string
	reconnectEvery   time.Duration
	resumeLastSeq    bool
	reconnectBaseURL string
	reconnectJitter  time.Duration
}

// WSConns summarizes connection outcomes.
type WSConns struct {
	Requested int `json:"requested"`
	Connected int `json:"connected"`
	Failed    int `json:"failed"`
}

// WSMessages summarizes received WebSocket messages.
type WSMessages struct {
	Snapshot         int64 `json:"snapshot"`
	Delta            int64 `json:"delta"`
	DeltaNoTimestamp int64 `json:"delta_no_timestamp"`
	ResyncRequired   int64 `json:"resync_required"`
	Pongs            int64 `json:"pongs"`
	Errors           int64 `json:"errors"`
	Bytes            int64 `json:"bytes"`
}

// WSSecBucket is one second of the WebSocket receive timeline.
type WSSecBucket struct {
	Second   int   `json:"second"`
	Delta    int64 `json:"delta"`
	Snapshot int64 `json:"snapshot"`
	Resync   int64 `json:"resync_required"`
	Errors   int64 `json:"errors"`
}

// WSReconnectStats summarizes reconnect behavior when --reconnect-every is set.
type WSReconnectStats struct {
	Attempts               int `json:"attempts"`
	Succeeded              int `json:"succeeded"`
	Failed                 int `json:"failed"`
	SnapshotAfterReconnect int `json:"snapshot_after_reconnect"`
	ReplayDeltaCount       int `json:"replay_delta_count"`
	ResyncRequired         int `json:"resync_required"`
	DuplicateSeq           int `json:"duplicate_seq"`
	SeqGap                 int `json:"seq_gap"`
}

// WSResult is the JSON output of `market-bench load ws`.
type WSResult struct {
	RunMeta
	Conns         WSConns                  `json:"conns"`
	Channels      []string                 `json:"channels"`
	Messages      WSMessages               `json:"messages"`
	FanoutMS      *LatencyStats            `json:"fanout_ms"`
	ByChannelKind map[string]*LatencyStats `json:"by_channel_kind"`
	PerSecond     []WSSecBucket            `json:"per_second"`
	Reconnect     WSReconnectStats         `json:"reconnect"`
	LastError     string                   `json:"last_error,omitempty"`
}

type wsState struct {
	mu        sync.Mutex
	conns     WSConns
	messages  WSMessages
	samples   []float64
	byKind    map[string][]float64
	buckets   []secCountsWS
	reconnect WSReconnectStats
	start     time.Time
	lastErr   string
}

type secCountsWS struct {
	delta, snapshot, resync, errors int64
}

type wsIncoming struct {
	Type    string          `json:"type"`
	Channel string          `json:"channel"`
	Seq     int64           `json:"seq"`
	Ts      string          `json:"ts"`
	Data    json.RawMessage `json:"data"`
}

type wsRunner struct {
	opts           loadWSOptions
	seed           SeedFile
	channels       []string
	tokens         []string
	wsURL          string
	reconnectWSURL string
	state          *wsState
}

func parseLoadWSOptions(args []string, stderr io.Writer) (loadWSOptions, int) {
	fs := flag.NewFlagSet("load ws", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := loadWSOptions{}
	durationRaw := "5s"
	fs.StringVar(&opts.seedFile, "seed-file", "", "seed.json path (required)")
	fs.StringVar(&opts.baseURL, "base-url", "http://127.0.0.1:8090", "market API base URL")
	fs.StringVar(&opts.scenario, "scenario", "default", "scenario label")
	fs.StringVar(&opts.tier, "tier", "default", "tier label")
	fs.IntVar(&opts.tierIndex, "tier-index", 0, "numeric tier order")
	fs.StringVar(&opts.runID, "run-id", "", "run id (default derived)")
	fs.IntVar(&opts.conns, "conns", 1, "number of concurrent WebSocket connections")
	fs.StringVar(&opts.channels, "channels", "", "comma-separated explicit channels (e.g. book.600001,trades.600001,market.status)")
	fs.IntVar(&opts.symbols, "symbols", 1, "symbols used to build default channels when --channels is empty")
	fs.StringVar(&durationRaw, "duration", durationRaw, "measurement duration (Go duration string)")
	fs.StringVar(&opts.out, "out", "", "result JSON output path (required)")
	reconnectEveryRaw := "0s"
	reconnectJitterRaw := "0s"
	fs.StringVar(&reconnectEveryRaw, "reconnect-every", reconnectEveryRaw, "drop and reconnect each connection every duration (0 = disabled)")
	fs.BoolVar(&opts.resumeLastSeq, "resume-last-seq", false, "on reconnect send last_seq per channel instead of requesting a fresh snapshot")
	fs.StringVar(&opts.reconnectBaseURL, "reconnect-base-url", "", "base URL used for reconnect (default same as --base-url; for cross-instance drills)")
	fs.StringVar(&reconnectJitterRaw, "reconnect-jitter", reconnectJitterRaw, "random jitter added to --reconnect-every")
	if err := fs.Parse(args); err != nil {
		return opts, 2
	}
	d, err := time.ParseDuration(durationRaw)
	if err != nil || d <= 0 {
		fmt.Fprintf(stderr, "invalid --duration %q\n", durationRaw)
		return opts, 2
	}
	opts.duration = d
	if opts.seedFile == "" || opts.out == "" {
		fmt.Fprintln(stderr, "--seed-file and --out are required")
		return opts, 2
	}
	if opts.conns < 1 {
		fmt.Fprintln(stderr, "--conns must be >= 1")
		return opts, 2
	}
	if opts.symbols < 1 {
		fmt.Fprintln(stderr, "--symbols must be >= 1")
		return opts, 2
	}
	if opts.tierIndex < 0 {
		fmt.Fprintln(stderr, "--tier-index must be non-negative")
		return opts, 2
	}
	reconnectEvery, err := time.ParseDuration(reconnectEveryRaw)
	if err != nil || reconnectEvery < 0 {
		fmt.Fprintf(stderr, "invalid --reconnect-every %q\n", reconnectEveryRaw)
		return opts, 2
	}
	opts.reconnectEvery = reconnectEvery
	jitter, err := time.ParseDuration(reconnectJitterRaw)
	if err != nil || jitter < 0 {
		fmt.Fprintf(stderr, "invalid --reconnect-jitter %q\n", reconnectJitterRaw)
		return opts, 2
	}
	opts.reconnectJitter = jitter
	return opts, 0
}

// RunLoadWS implements `market-bench load ws`.
func RunLoadWS(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, code := parseLoadWSOptions(args, stderr)
	if code != 0 {
		return code
	}
	seed, err := readSeedFile(opts.seedFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	channels, err := resolveWSChannels(opts, seed)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	tokens := make([]string, 0, len(seed.Humans))
	for _, h := range seed.Humans {
		tokens = append(tokens, h.Token)
	}
	if len(tokens) == 0 {
		tokens = append(tokens, seed.AdminToken)
	}
	wsURL, err := buildWSURL(opts.baseURL, seed.MarketID)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	reconnectWSURL := wsURL
	if strings.TrimSpace(opts.reconnectBaseURL) != "" {
		reconnectWSURL, err = buildWSURL(opts.reconnectBaseURL, seed.MarketID)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	runID := opts.runID
	if runID == "" {
		runID = newRunID("load-ws")
	}
	state := &wsState{
		conns:   WSConns{Requested: opts.conns},
		byKind:  map[string][]float64{},
		buckets: make([]secCountsWS, int(opts.duration.Seconds())+8),
		start:   time.Now(),
	}
	runner := &wsRunner{opts: opts, seed: seed, channels: channels, tokens: tokens, wsURL: wsURL, reconnectWSURL: reconnectWSURL, state: state}
	started := time.Now().UTC()
	runner.run(ctx)
	ended := time.Now().UTC()

	meta := newRunMeta("load-ws", runID, opts.scenario, opts.tier, opts.tierIndex)
	meta.StartedAt = formatTime(started)
	meta.EndedAt = formatTime(ended)
	meta.DurationSeconds = roundTo(ended.Sub(started).Seconds(), 3)
	meta.Config = map[string]any{
		"conns": opts.conns, "channels": channels, "duration_seconds": opts.duration.Seconds(),
		"reconnect_every_ms": opts.reconnectEvery.Milliseconds(), "resume_last_seq": opts.resumeLastSeq,
		"reconnect_base_url": opts.reconnectBaseURL, "reconnect_jitter_ms": opts.reconnectJitter.Milliseconds(),
	}

	state.mu.Lock()
	conns := state.conns
	messages := state.messages
	samples := append([]float64(nil), state.samples...)
	byKind := make(map[string]*LatencyStats, len(state.byKind))
	for k, v := range state.byKind {
		byKind[k] = summarizeSamples(v)
	}
	bucketCopy := append([]secCountsWS(nil), state.buckets...)
	lastErr := state.lastErr
	reconnectStats := state.reconnect
	state.mu.Unlock()
	perSecond := make([]WSSecBucket, 0, len(bucketCopy))
	for i, b := range bucketCopy {
		if b.delta == 0 && b.snapshot == 0 && b.resync == 0 && b.errors == 0 {
			continue
		}
		perSecond = append(perSecond, WSSecBucket{Second: i, Delta: b.delta, Snapshot: b.snapshot, Resync: b.resync, Errors: b.errors})
	}
	result := WSResult{
		RunMeta:       meta,
		Conns:         conns,
		Channels:      channels,
		Messages:      messages,
		FanoutMS:      summarizeSamples(samples),
		ByChannelKind: byKind,
		PerSecond:     perSecond,
		Reconnect:     reconnectStats,
		LastError:     lastErr,
	}
	if err := writeJSONFile(opts.out, result); err != nil {
		fmt.Fprintf(stderr, "write result: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "load ws run_id=%s conns=%d/%d delta=%d fanout_p99_ms=%v out=%s\n",
		runID, conns.Connected, conns.Requested, messages.Delta,
		func() any {
			if result.FanoutMS == nil {
				return nil
			}
			return result.FanoutMS.P99
		}(), opts.out)
	return 0
}

func resolveWSChannels(opts loadWSOptions, seed SeedFile) ([]string, error) {
	var channels []string
	if strings.TrimSpace(opts.channels) != "" {
		seen := map[string]bool{}
		for _, raw := range strings.Split(opts.channels, ",") {
			ch := strings.TrimSpace(raw)
			if ch == "" || seen[ch] {
				continue
			}
			seen[ch] = true
			channels = append(channels, ch)
		}
	} else {
		if opts.symbols > len(seed.Symbols) {
			return nil, fmt.Errorf("--symbols %d exceeds seeded symbols %d", opts.symbols, len(seed.Symbols))
		}
		for _, sym := range seed.Symbols[:opts.symbols] {
			channels = append(channels, "book."+sym.Symbol, "trades."+sym.Symbol)
		}
		channels = append(channels, "market.status")
	}
	if len(channels) == 0 {
		return nil, fmt.Errorf("no channels resolved")
	}
	if len(channels) > 32 {
		return nil, fmt.Errorf("per-connection channel count %d exceeds server limit 32", len(channels))
	}
	return channels, nil
}

func buildWSURL(baseURL, marketID string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil {
		return "", fmt.Errorf("parse base-url: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported base-url scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/market/ws"
	q := u.Query()
	q.Set("market_id", marketID)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (r *wsRunner) run(ctx context.Context) {
	runCtx, cancel := context.WithTimeout(ctx, r.opts.duration)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < r.opts.conns; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r.connect(runCtx, idx)
		}(i)
	}
	wg.Wait()
}

func (r *wsRunner) recordConnectFailure(err error) {
	r.state.mu.Lock()
	r.state.conns.Failed++
	if r.state.lastErr == "" && err != nil {
		r.state.lastErr = err.Error()
	}
	r.state.mu.Unlock()
}

type wsConnTrack struct {
	lastSeq     map[string]int64
	isReconnect bool
	firstSeen   map[string]bool
}

func (r *wsRunner) connect(ctx context.Context, idx int) {
	token := r.tokens[idx%len(r.tokens)]
	var track *wsConnTrack
	first := true
	for {
		if ctx.Err() != nil {
			return
		}
		if !first {
			r.state.mu.Lock()
			r.state.reconnect.Attempts++
			r.state.mu.Unlock()
		}
		targetURL := r.wsURL
		if !first {
			targetURL = r.reconnectWSURL
		}
		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
		opts.HTTPHeader.Set("Cookie", "qs_session="+token)
		conn, _, err := websocket.Dial(dialCtx, targetURL, opts)
		cancel()
		if err != nil {
			if first {
				r.recordConnectFailure(err)
				return
			}
			r.state.mu.Lock()
			r.state.reconnect.Failed++
			if r.state.lastErr == "" {
				r.state.lastErr = err.Error()
			}
			r.state.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		sub := map[string]any{"type": "subscribe", "channels": r.channels}
		if !first && r.opts.resumeLastSeq && track != nil {
			ls := map[string]int64{}
			for _, ch := range r.channels {
				if seq := track.lastSeq[ch]; seq > 0 {
					ls[ch] = seq
				}
			}
			if len(ls) > 0 {
				sub["last_seq"] = ls
			}
		}
		payload, _ := json.Marshal(sub)
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		err = conn.Write(wctx, websocket.MessageText, payload)
		wcancel()
		if err != nil {
			_ = conn.CloseNow()
			if first {
				r.recordConnectFailure(err)
				return
			}
			r.state.mu.Lock()
			r.state.reconnect.Failed++
			r.state.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		r.state.mu.Lock()
		if first {
			r.state.conns.Connected++
		} else {
			r.state.reconnect.Succeeded++
		}
		r.state.mu.Unlock()
		if track == nil {
			track = &wsConnTrack{lastSeq: map[string]int64{}, firstSeen: map[string]bool{}}
		}
		track.isReconnect = !first
		track.firstSeen = map[string]bool{}
		first = false
		readCtx := ctx
		cancelRead := func() {}
		if r.opts.reconnectEvery > 0 {
			lifetime := r.opts.reconnectEvery
			if r.opts.reconnectJitter > 0 {
				j := time.Duration(time.Now().UnixNano() % int64(r.opts.reconnectJitter))
				lifetime += j
			}
			readCtx, cancelRead = context.WithTimeout(ctx, lifetime)
		}
		for {
			_, data, err := conn.Read(readCtx)
			if err != nil {
				break
			}
			r.recordMessage(data, track)
		}
		cancelRead()
		_ = conn.Close(websocket.StatusNormalClosure, "done")
		_ = conn.CloseNow()
		if ctx.Err() != nil || r.opts.reconnectEvery <= 0 {
			return
		}
	}
}

func (r *wsRunner) recordMessage(data []byte, track *wsConnTrack) {
	var msg wsIncoming
	if err := json.Unmarshal(data, &msg); err != nil {
		r.state.mu.Lock()
		r.state.messages.Errors++
		r.state.mu.Unlock()
		return
	}
	now := time.Now()
	var latencies []float64
	kind := ""
	noTS := false
	switch msg.Type {
	case "delta":
		kind, latencies, noTS = extractWSLatencies(msg.Channel, msg.Data, now)
	case "snapshot", "resync_required", "error", "pong":
	}
	r.state.mu.Lock()
	st := r.state
	st.messages.Bytes += int64(len(data))
	idx := int(now.Sub(st.start).Seconds())
	if idx < 0 {
		idx = 0
	}
	if idx >= len(st.buckets) {
		idx = len(st.buckets) - 1
	}
	sec := &st.buckets[idx]
	switch msg.Type {
	case "snapshot":
		st.messages.Snapshot++
		sec.snapshot++
	case "delta":
		st.messages.Delta++
		sec.delta++
		if noTS {
			st.messages.DeltaNoTimestamp++
		}
		for _, v := range latencies {
			st.samples = append(st.samples, v)
			st.byKind[kind] = append(st.byKind[kind], v)
		}
	case "resync_required":
		st.messages.ResyncRequired++
		sec.resync++
	case "pong":
		st.messages.Pongs++
	case "error":
		st.messages.Errors++
		sec.errors++
		if st.lastErr == "" {
			st.lastErr = truncateString(string(msg.Data), 300)
		}
	}
	if track != nil {
		switch msg.Type {
		case "snapshot", "delta":
			if msg.Seq > 0 {
				if prev, ok := track.lastSeq[msg.Channel]; ok {
					if msg.Type == "delta" && msg.Seq <= prev {
						st.reconnect.DuplicateSeq++
					}
					if msg.Type == "delta" && msg.Seq > prev+1 {
						st.reconnect.SeqGap++
					}
				}
				if msg.Seq > track.lastSeq[msg.Channel] {
					track.lastSeq[msg.Channel] = msg.Seq
				}
				if track.isReconnect && !track.firstSeen[msg.Channel] {
					if msg.Type == "snapshot" {
						st.reconnect.SnapshotAfterReconnect++
					} else {
						st.reconnect.ReplayDeltaCount++
					}
				}
				track.firstSeen[msg.Channel] = true
			}
		case "resync_required":
			if track.isReconnect {
				st.reconnect.ResyncRequired++
			}
		}
	}
	st.mu.Unlock()
}

// extractWSLatencies computes client-receive time minus the event's DB
// timestamp for delta payloads that carry one.
func extractWSLatencies(channel string, data json.RawMessage, recv time.Time) (kind string, samples []float64, noTimestamp bool) {
	add := func(ts string) {
		if t, ok := parseTimeAny(ts); ok {
			samples = append(samples, recv.Sub(t).Seconds()*1000)
		} else {
			noTimestamp = true
		}
	}
	switch {
	case strings.HasPrefix(channel, "book."):
		var d struct {
			Ts string `json:"ts"`
		}
		if err := json.Unmarshal(data, &d); err != nil || d.Ts == "" {
			return "book", nil, true
		}
		add(d.Ts)
		return "book", samples, noTimestamp
	case strings.HasPrefix(channel, "trades."):
		var d struct {
			Trades []struct {
				CreatedAt string `json:"created_at"`
			} `json:"trades"`
		}
		if err := json.Unmarshal(data, &d); err != nil || len(d.Trades) == 0 {
			return "trades", nil, true
		}
		for _, t := range d.Trades {
			if t.CreatedAt == "" {
				noTimestamp = true
				continue
			}
			add(t.CreatedAt)
		}
		return "trades", samples, noTimestamp
	case channel == "private.orders":
		var d struct {
			Events []struct {
				UpdatedAt string `json:"updated_at"`
			} `json:"events"`
		}
		if err := json.Unmarshal(data, &d); err != nil || len(d.Events) == 0 {
			return "private_orders", nil, true
		}
		for _, e := range d.Events {
			if e.UpdatedAt == "" {
				noTimestamp = true
				continue
			}
			add(e.UpdatedAt)
		}
		return "private_orders", samples, noTimestamp
	default:
		return "", nil, false
	}
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
