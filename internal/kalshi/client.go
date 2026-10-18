package kalshi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	// ProdBaseURL is the recommended production REST base since 2026-05-07
	// (docs.kalshi.com/getting_started/api_environments). Market data needs no auth.
	ProdBaseURL = "https://external-api.kalshi.com/trade-api/v2"
	// LegacyProdBaseURL still serves the same API.
	LegacyProdBaseURL = "https://api.elections.kalshi.com/trade-api/v2"
	// DemoBaseURL is the paper-trading environment (separate account + keys).
	DemoBaseURL = "https://external-api.demo.kalshi.co/trade-api/v2"
	// ProdWSURL / DemoWSURL are the WebSocket endpoints.
	ProdWSURL = "wss://external-api-ws.kalshi.com/trade-api/ws/v2"
	DemoWSURL = "wss://external-api-ws.demo.kalshi.co/trade-api/ws/v2"
)

// Client talks to the Kalshi Trade API v2. Public market-data calls work
// without a Signer; portfolio calls require one.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Signer  *Signer
	UA      string

	limiter *limiter
}

// Option configures a Client.
type Option func(*Client)

// WithSigner enables authenticated endpoints.
func WithSigner(s *Signer) Option { return func(c *Client) { c.Signer = s } }

// WithHTTPClient overrides the HTTP client (timeouts, transport).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.HTTP = h } }

// WithRateLimit caps requests per second (Kalshi Basic tier is ~10 r/s for
// reads; verify your tier). 0 disables client-side limiting.
func WithRateLimit(perSecond float64) Option {
	return func(c *Client) {
		if perSecond > 0 {
			c.limiter = newLimiter(perSecond)
		}
	}
}

// New returns a Client for baseURL (ProdBaseURL or DemoBaseURL).
func New(baseURL string, opts ...Option) *Client {
	c := &Client{
		BaseURL: baseURL,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
		UA:      "kalshigoldmine-xscan/0.1",
		limiter: newLimiter(8),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// APIError is a non-2xx response.
type APIError struct {
	Status int
	Body   string
	Path   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("kalshi: %s -> HTTP %d: %s", e.Path, e.Status, truncate(e.Body, 300))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	if c.limiter != nil {
		if err := c.limiter.wait(ctx); err != nil {
			return err
		}
	}
	u, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return err
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UA)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Signer != nil {
		hdrs, err := c.Signer.Headers(method, u.Path)
		if err != nil {
			return err
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Body: string(data), Path: path}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *Client) requireAuth() error {
	if c.Signer == nil {
		return errors.New("kalshi: this endpoint requires a Signer (API key id + RSA private key)")
	}
	return nil
}

// ---- Public market data ----

// MarketsQuery filters GET /markets.
type MarketsQuery struct {
	SeriesTicker   string
	EventTicker    string
	Status         string // unopened | open | paused | closed | settled (one only)
	ExcludeMVE     bool   // mve_filter=exclude: skip the thousands of combo (parlay) markets
	IncludeOnlyMVE bool   // mve_filter=only
	Tickers        []string
	MinCloseTS     int64
	MaxCloseTS     int64
	Limit          int // 1..1000
	Cursor         string
}

func (q MarketsQuery) values() url.Values {
	v := url.Values{}
	set := func(k, s string) {
		if s != "" {
			v.Set(k, s)
		}
	}
	set("series_ticker", q.SeriesTicker)
	set("event_ticker", q.EventTicker)
	set("status", q.Status)
	set("cursor", q.Cursor)
	if q.ExcludeMVE {
		set("mve_filter", "exclude")
	} else if q.IncludeOnlyMVE {
		set("mve_filter", "only")
	}
	if len(q.Tickers) > 0 {
		set("tickers", joinComma(q.Tickers))
	}
	if q.MinCloseTS > 0 {
		set("min_close_ts", strconv.FormatInt(q.MinCloseTS, 10))
	}
	if q.MaxCloseTS > 0 {
		set("max_close_ts", strconv.FormatInt(q.MaxCloseTS, 10))
	}
	if q.Limit > 0 {
		set("limit", strconv.Itoa(q.Limit))
	}
	return v
}

func joinComma(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

// Markets returns one page of markets and the next cursor ("" when done).
func (c *Client) Markets(ctx context.Context, q MarketsQuery) ([]Market, string, error) {
	var resp struct {
		Markets []Market `json:"markets"`
		Cursor  string   `json:"cursor"`
	}
	if q.Limit == 0 {
		q.Limit = 200
	}
	if err := c.do(ctx, http.MethodGet, "/markets", q.values(), nil, &resp); err != nil {
		return nil, "", err
	}
	return resp.Markets, resp.Cursor, nil
}

// AllMarkets pages through every market matching q (capped at maxPages).
func (c *Client) AllMarkets(ctx context.Context, q MarketsQuery, maxPages int) ([]Market, error) {
	var all []Market
	for i := 0; i < maxPages || maxPages <= 0; i++ {
		page, cursor, err := c.Markets(ctx, q)
		if err != nil {
			return all, err
		}
		all = append(all, page...)
		if cursor == "" || len(page) == 0 {
			break
		}
		q.Cursor = cursor
	}
	return all, nil
}

// Market fetches one market by ticker.
func (c *Client) Market(ctx context.Context, ticker string) (Market, error) {
	var resp struct {
		Market Market `json:"market"`
	}
	err := c.do(ctx, http.MethodGet, "/markets/"+url.PathEscape(ticker), nil, nil, &resp)
	return resp.Market, err
}

// EventsQuery filters GET /events.
type EventsQuery struct {
	SeriesTicker      string
	Status            string
	WithNestedMarkets bool
	Limit             int
	Cursor            string
}

// Events returns one page of events.
func (c *Client) Events(ctx context.Context, q EventsQuery) ([]Event, string, error) {
	v := url.Values{}
	if q.SeriesTicker != "" {
		v.Set("series_ticker", q.SeriesTicker)
	}
	if q.Status != "" {
		v.Set("status", q.Status)
	}
	if q.WithNestedMarkets {
		v.Set("with_nested_markets", "true")
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	var resp struct {
		Events []Event `json:"events"`
		Cursor string  `json:"cursor"`
	}
	if err := c.do(ctx, http.MethodGet, "/events", v, nil, &resp); err != nil {
		return nil, "", err
	}
	return resp.Events, resp.Cursor, nil
}

// Event fetches one event (optionally with nested markets).
func (c *Client) Event(ctx context.Context, eventTicker string, withMarkets bool) (Event, error) {
	v := url.Values{}
	if withMarkets {
		v.Set("with_nested_markets", "true")
	}
	var resp struct {
		Event Event `json:"event"`
	}
	err := c.do(ctx, http.MethodGet, "/events/"+url.PathEscape(eventTicker), v, nil, &resp)
	return resp.Event, err
}

// SeriesList lists series, optionally filtered by category ("Politics", ...).
func (c *Client) SeriesList(ctx context.Context, category string, limit int) ([]Series, error) {
	v := url.Values{}
	if category != "" {
		v.Set("category", category)
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	var resp struct {
		Series []Series `json:"series"`
	}
	err := c.do(ctx, http.MethodGet, "/series", v, nil, &resp)
	return resp.Series, err
}

// Series fetches one series (fee type, settlement sources).
func (c *Client) Series(ctx context.Context, ticker string) (Series, error) {
	var resp struct {
		Series Series `json:"series"`
	}
	err := c.do(ctx, http.MethodGet, "/series/"+url.PathEscape(ticker), nil, nil, &resp)
	return resp.Series, err
}

// Orderbook returns resting bids on both sides, up to depth levels each.
func (c *Client) Orderbook(ctx context.Context, ticker string, depth int) (Orderbook, error) {
	v := url.Values{}
	if depth > 0 {
		v.Set("depth", strconv.Itoa(depth))
	}
	var resp struct {
		FP Orderbook `json:"orderbook_fp"`
		// Legacy integer-cent book, in case an environment still sends it.
		Legacy struct {
			Yes [][2]float64 `json:"yes"`
			No  [][2]float64 `json:"no"`
		} `json:"orderbook"`
	}
	if err := c.do(ctx, http.MethodGet, "/markets/"+url.PathEscape(ticker)+"/orderbook", v, nil, &resp); err != nil {
		return Orderbook{}, err
	}
	if len(resp.FP.Yes)+len(resp.FP.No) == 0 && len(resp.Legacy.Yes)+len(resp.Legacy.No) > 0 {
		conv := func(in [][2]float64) []Level {
			out := make([]Level, 0, len(in))
			for _, l := range in {
				out = append(out, Level{
					Price: Decimal(strconv.FormatFloat(l[0]/100, 'f', 4, 64)),
					Size:  Decimal(strconv.FormatFloat(l[1], 'f', 2, 64)),
				})
			}
			return out
		}
		return Orderbook{Yes: conv(resp.Legacy.Yes), No: conv(resp.Legacy.No)}, nil
	}
	return resp.FP, nil
}

// Trades returns recent public prints for a ticker (newest first).
func (c *Client) Trades(ctx context.Context, ticker string, limit int, cursor string) ([]Trade, string, error) {
	v := url.Values{"ticker": {ticker}}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	if cursor != "" {
		v.Set("cursor", cursor)
	}
	var resp struct {
		Trades []Trade `json:"trades"`
		Cursor string  `json:"cursor"`
	}
	if err := c.do(ctx, http.MethodGet, "/markets/trades", v, nil, &resp); err != nil {
		return nil, "", err
	}
	return resp.Trades, resp.Cursor, nil
}

// Candlesticks returns OHLC candles. periodMinutes must be 1, 60 or 1440.
func (c *Client) Candlesticks(ctx context.Context, seriesTicker, ticker string, start, end time.Time, periodMinutes int) ([]Candlestick, error) {
	v := url.Values{
		"start_ts":        {strconv.FormatInt(start.Unix(), 10)},
		"end_ts":          {strconv.FormatInt(end.Unix(), 10)},
		"period_interval": {strconv.Itoa(periodMinutes)},
	}
	var resp struct {
		Candlesticks []Candlestick `json:"candlesticks"`
	}
	path := "/series/" + url.PathEscape(seriesTicker) + "/markets/" + url.PathEscape(ticker) + "/candlesticks"
	err := c.do(ctx, http.MethodGet, path, v, nil, &resp)
	return resp.Candlesticks, err
}

// ExchangeStatus reports whether trading is active (check before trading).
func (c *Client) ExchangeStatus(ctx context.Context) (ExchangeStatus, error) {
	var out ExchangeStatus
	err := c.do(ctx, http.MethodGet, "/exchange/status", nil, nil, &out)
	return out, err
}

// ---- Authenticated portfolio endpoints ----

// Balance returns account balance.
func (c *Client) Balance(ctx context.Context) (Balance, error) {
	var out Balance
	if err := c.requireAuth(); err != nil {
		return out, err
	}
	err := c.do(ctx, http.MethodGet, "/portfolio/balance", nil, nil, &out)
	return out, err
}

// Positions returns open market positions.
func (c *Client) Positions(ctx context.Context) ([]Position, error) {
	if err := c.requireAuth(); err != nil {
		return nil, err
	}
	var resp struct {
		MarketPositions []Position `json:"market_positions"`
	}
	err := c.do(ctx, http.MethodGet, "/portfolio/positions", nil, nil, &resp)
	return resp.MarketPositions, err
}

// CreateOrder places a V2 limit order (POST /portfolio/events/orders).
// Always set ClientOrderID to a UUID so a retried request is idempotent
// (duplicates are rejected with HTTP 409).
func (c *Client) CreateOrder(ctx context.Context, req OrderRequest) (OrderResponse, error) {
	var out OrderResponse
	if err := c.requireAuth(); err != nil {
		return out, err
	}
	if req.TimeInForce == "" {
		req.TimeInForce = TIFGoodTillCanceled
	}
	if req.SelfTradePreventionType == "" {
		req.SelfTradePreventionType = STPTakerAtCross
	}
	err := c.do(ctx, http.MethodPost, "/portfolio/events/orders", nil, req, &out)
	return out, err
}

// CancelOrder cancels a resting order (DELETE /portfolio/events/orders/{id}).
// marketTicker lets Kalshi route to the right exchange shard.
func (c *Client) CancelOrder(ctx context.Context, orderID, marketTicker string) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	v := url.Values{}
	if marketTicker != "" {
		v.Set("market_ticker", marketTicker)
	}
	return c.do(ctx, http.MethodDelete, "/portfolio/events/orders/"+url.PathEscape(orderID), v, nil, nil)
}

// CancelAll cancels every resting order (DELETE /portfolio/events/orders).
func (c *Client) CancelAll(ctx context.Context) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, "/portfolio/events/orders", nil, nil, nil)
}

// Orders lists orders (GET /portfolio/orders); status may be resting|canceled|executed.
func (c *Client) Orders(ctx context.Context, ticker, status string, limit int) ([]Order, error) {
	if err := c.requireAuth(); err != nil {
		return nil, err
	}
	v := url.Values{}
	if ticker != "" {
		v.Set("ticker", ticker)
	}
	if status != "" {
		v.Set("status", status)
	}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	var resp struct {
		Orders []Order `json:"orders"`
	}
	err := c.do(ctx, http.MethodGet, "/portfolio/orders", v, nil, &resp)
	return resp.Orders, err
}

// ---- tiny token-bucket limiter (stdlib only) ----

type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newLimiter(perSecond float64) *limiter {
	return &limiter{interval: time.Duration(float64(time.Second) / perSecond)}
}

func (l *limiter) wait(ctx context.Context) error {
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	wait := l.next.Sub(now)
	l.next = l.next.Add(l.interval)
	l.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
