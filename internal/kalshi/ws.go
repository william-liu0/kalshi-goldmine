package kalshi

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// WSSignPath is what the WebSocket upgrade request signs: "GET" + this path.
const WSSignPath = "/trade-api/ws/v2"

// SubscribeCmd is a client->server command.
type SubscribeCmd struct {
	ID     int             `json:"id"`
	Cmd    string          `json:"cmd"` // subscribe | unsubscribe | update_subscription | list_subscriptions
	Params SubscribeParams `json:"params,omitempty"`
}

// SubscribeParams carries channel and market selections.
type SubscribeParams struct {
	Channels      []string `json:"channels,omitempty"`
	MarketTickers []string `json:"market_tickers,omitempty"` // omit on ticker/fill to receive all markets
	SIDs          []int    `json:"sids,omitempty"`           // update_subscription / unsubscribe
	Action        string   `json:"action,omitempty"`         // add_markets | delete_markets | get_snapshot
}

// Envelope is the server->client frame. Check Seq per SID for gaps on
// orderbook_delta and re-snapshot (update_subscription action=get_snapshot).
type Envelope struct {
	ID          int             `json:"id,omitempty"`
	Type        string          `json:"type"` // subscribed | orderbook_snapshot | orderbook_delta | ticker | trade | fill | market_lifecycle_v2 | error | ...
	SID         int             `json:"sid,omitempty"`
	Seq         int64           `json:"seq,omitempty"`
	SendingTSMs int64           `json:"sending_ts_ms,omitempty"`
	Msg         json.RawMessage `json:"msg"`
}

// OrderbookDelta is one book change; DeltaFP is signed.
type OrderbookDelta struct {
	MarketTicker  string  `json:"market_ticker"`
	PriceDollars  Decimal `json:"price_dollars"`
	DeltaFP       Decimal `json:"delta_fp"`
	Side          string  `json:"side"` // yes | no
	TSMs          int64   `json:"ts_ms"`
	ClientOrderID string  `json:"client_order_id,omitempty"` // only when your order caused it
}

// OrderbookSnapshot is the full book on subscribe / get_snapshot.
type OrderbookSnapshot struct {
	MarketTicker string  `json:"market_ticker"`
	YesDollarsFP []Level `json:"yes_dollars_fp"`
	NoDollarsFP  []Level `json:"no_dollars_fp"`
}

// TickerMsg is a ticker channel update (fires on any field change).
type TickerMsg struct {
	MarketTicker string  `json:"market_ticker"`
	YesBid       Decimal `json:"yes_bid_dollars"`
	YesAsk       Decimal `json:"yes_ask_dollars"`
	Price        Decimal `json:"price_dollars"`
	VolumeFP     Decimal `json:"volume_fp"`
	OpenInterest Decimal `json:"open_interest_fp"`
	TSMs         int64   `json:"ts"`
}

// FillMsg is a fill on one of your orders.
type FillMsg struct {
	TradeID        string  `json:"trade_id"`
	OrderID        string  `json:"order_id"`
	ClientOrderID  string  `json:"client_order_id"`
	MarketTicker   string  `json:"market_ticker"`
	IsTaker        bool    `json:"is_taker"`
	OutcomeSide    string  `json:"outcome_side"`
	BookSide       string  `json:"book_side"`
	YesPrice       Decimal `json:"yes_price_dollars"`
	CountFP        Decimal `json:"count_fp"`
	FeeCost        Decimal `json:"fee_cost"`
	PostPositionFP Decimal `json:"post_position_fp"`
	TSMs           int64   `json:"ts_ms"`
}

// Stream keeps a WebSocket session alive with reconnect, backoff and pings,
// re-sending Subs after every reconnect and forwarding frames to Out.
type Stream struct {
	URL     string // ProdWSURL or DemoWSURL
	Signer  *Signer
	Subs    []SubscribeCmd
	Log     *slog.Logger
	Out     chan<- Envelope
	ReadMax int64 // bytes; orderbook snapshots can exceed the 32 KiB default
}

// Run blocks until ctx is cancelled.
func (s *Stream) Run(ctx context.Context) error {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	backoff := time.Second
	for {
		start := time.Now()
		err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second // a stable session resets the backoff
		}
		s.Log.Warn("kalshi ws disconnected", "err", err, "retry_in", backoff)
		jitter := time.Duration(rand.Int63n(int64(backoff/2) + 1))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff + jitter):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (s *Stream) runOnce(ctx context.Context) error {
	h := http.Header{}
	if s.Signer != nil {
		hdrs, err := s.Signer.Headers(http.MethodGet, WSSignPath)
		if err != nil {
			return err
		}
		for k, v := range hdrs {
			h.Set(k, v)
		}
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	c, _, err := websocket.Dial(dctx, s.URL, &websocket.DialOptions{HTTPHeader: h})
	cancel()
	if err != nil {
		return err
	}
	defer c.CloseNow()
	if s.ReadMax > 0 {
		c.SetReadLimit(s.ReadMax)
	} else {
		c.SetReadLimit(4 << 20)
	}
	for _, sub := range s.Subs {
		if err := wsjson.Write(ctx, c, sub); err != nil {
			return err
		}
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	errc := make(chan error, 2)
	// Kalshi pings every 10 s ("heartbeat"); coder/websocket answers pongs
	// inside Reader. Our own ping detects a dead peer within ~15 s.
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				errc <- ctx.Err()
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(ctx, 5*time.Second)
				err := c.Ping(pctx)
				pc()
				if err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	go func() {
		for {
			var env Envelope
			if err := wsjson.Read(ctx, c, &env); err != nil {
				errc <- err
				return
			}
			if env.Type == "error" {
				s.Log.Error("kalshi ws error frame", "msg", string(env.Msg))
			}
			select {
			case s.Out <- env:
			case <-ctx.Done():
				errc <- ctx.Err()
				return
			}
		}
	}()
	return <-errc
}
