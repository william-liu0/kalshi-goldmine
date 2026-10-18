// Package scanner schedules Grok x_search/web_search queries per topic,
// anchors each query on the live Kalshi market, and emits Signal records.
//
// Cost note: x_search bills $5 per 1,000 posts fetched plus tokens, so a
// request typically costs $0.10–$0.25. Blind polling of 20 topics every
// minute would run to five figures per month. Use long intervals here and
// drive the fast path from a push feed (see internal/xstream) that triggers
// ScanOnce only when a watched account posts.
package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"kalshigoldmine/internal/fees"
	"kalshigoldmine/internal/kalshi"
	"kalshigoldmine/internal/signal"
	"kalshigoldmine/internal/xai"
)

// Topic is one recurring question tied to a market (or a series whose most
// active open market is picked automatically).
type Topic struct {
	ID              string   `json:"id"`
	MarketTicker    string   `json:"market_ticker,omitempty"`
	SeriesTicker    string   `json:"series_ticker,omitempty"`
	TitleContains   string   `json:"title_contains,omitempty"` // narrow the series pick
	Query           string   `json:"query"`
	Handles         []string `json:"handles,omitempty"`          // allowed_x_handles (≤20)
	ExcludedHandles []string `json:"excluded_handles,omitempty"` // ignored if Handles set
	WebDomains      []string `json:"web_domains,omitempty"`      // adds web_search restricted to these
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	WindowMinutes   int      `json:"window_minutes,omitempty"`
	Images          bool     `json:"images,omitempty"`
	Disabled        bool     `json:"disabled,omitempty"`
}

// Config is the watchlist file.
type Config struct {
	Model           string  `json:"model"`
	MaxTurns        int     `json:"max_turns"`
	WindowMinutes   int     `json:"window_minutes"`
	IntervalSeconds int     `json:"interval_seconds"`
	HourlyBudgetUSD float64 `json:"hourly_budget_usd"`
	KalshiBaseURL   string  `json:"kalshi_base_url"`
	FeeMultiplier   float64 `json:"fee_multiplier"`
	Topics          []Topic `json:"topics"`
}

// LoadConfig reads a JSON watchlist and applies defaults.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("scanner: parse %s: %w", path, err)
	}
	c.applyDefaults()
	return c, nil
}

func (c *Config) applyDefaults() {
	if c.Model == "" {
		c.Model = xai.DefaultModel
	}
	if c.MaxTurns <= 0 {
		c.MaxTurns = 2
	}
	if c.WindowMinutes <= 0 {
		c.WindowMinutes = 30
	}
	if c.IntervalSeconds <= 0 {
		c.IntervalSeconds = 600
	}
	if c.HourlyBudgetUSD <= 0 {
		c.HourlyBudgetUSD = 5
	}
	if c.KalshiBaseURL == "" {
		c.KalshiBaseURL = kalshi.ProdBaseURL
	}
	if c.FeeMultiplier <= 0 {
		c.FeeMultiplier = 1
	}
	for i := range c.Topics {
		if c.Topics[i].IntervalSeconds <= 0 {
			c.Topics[i].IntervalSeconds = c.IntervalSeconds
		}
		if c.Topics[i].WindowMinutes <= 0 {
			c.Topics[i].WindowMinutes = c.WindowMinutes
		}
		if c.Topics[i].ID == "" {
			c.Topics[i].ID = fmt.Sprintf("topic-%d", i+1)
		}
	}
}

// Scanner runs topics against Grok and Kalshi.
type Scanner struct {
	Cfg    Config
	Kalshi *kalshi.Client
	XAI    *xai.Client
	Log    *log.Logger

	mu         sync.Mutex
	seen       map[string]time.Time // post URL -> first seen
	spent      float64
	spentSince time.Time
	series     map[string]kalshi.Series
}

// New builds a Scanner.
func New(cfg Config, k *kalshi.Client, x *xai.Client) *Scanner {
	cfg.applyDefaults()
	return &Scanner{
		Cfg:        cfg,
		Kalshi:     k,
		XAI:        x,
		Log:        log.New(os.Stderr, "scanner ", log.LstdFlags|log.Lmsgprefix),
		seen:       map[string]time.Time{},
		spentSince: time.Now(),
		series:     map[string]kalshi.Series{},
	}
}

// ErrBudget is returned when the hourly spend cap is hit.
var ErrBudget = errors.New("scanner: hourly xAI budget exhausted")

// SpentUSD reports spend in the current hourly window.
func (s *Scanner) SpentUSD() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollBudgetLocked()
	return s.spent
}

func (s *Scanner) rollBudgetLocked() {
	if time.Since(s.spentSince) > time.Hour {
		s.spent = 0
		s.spentSince = time.Now()
	}
}

// ResolveMarket finds the market a topic refers to.
func (s *Scanner) ResolveMarket(ctx context.Context, t Topic) (*kalshi.Market, error) {
	if t.MarketTicker != "" {
		m, err := s.Kalshi.Market(ctx, t.MarketTicker)
		if err != nil {
			return nil, err
		}
		return &m, nil
	}
	if t.SeriesTicker == "" {
		return nil, nil
	}
	ms, err := s.Kalshi.AllMarkets(ctx, kalshi.MarketsQuery{SeriesTicker: t.SeriesTicker, Status: "open", Limit: 200, ExcludeMVE: true}, 5)
	if err != nil {
		return nil, err
	}
	var cands []kalshi.Market
	for _, m := range ms {
		if t.TitleContains != "" && !strings.Contains(strings.ToLower(m.Title+" "+m.YesSubTitle), strings.ToLower(t.TitleContains)) {
			continue
		}
		cands = append(cands, m)
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("scanner: no open market for series %s (title_contains=%q)", t.SeriesTicker, t.TitleContains)
	}
	sort.Slice(cands, func(i, j int) bool {
		vi, vj := cands[i].Volume24h.Float(), cands[j].Volume24h.Float()
		if vi == vj {
			return cands[i].Volume.Float() > cands[j].Volume.Float()
		}
		return vi > vj
	})
	return &cands[0], nil
}

func (s *Scanner) settlementURLs(ctx context.Context, m *kalshi.Market) []string {
	if m == nil {
		return nil
	}
	st := seriesOf(m.Ticker)
	s.mu.Lock()
	ser, ok := s.series[st]
	s.mu.Unlock()
	if !ok {
		var err error
		ser, err = s.Kalshi.Series(ctx, st)
		if err != nil {
			return nil
		}
		s.mu.Lock()
		s.series[st] = ser
		s.mu.Unlock()
	}
	var urls []string
	for _, src := range ser.SettlementSources {
		if src.URL != "" {
			urls = append(urls, src.URL)
		}
	}
	return urls
}

func seriesOf(ticker string) string {
	if i := strings.IndexByte(ticker, '-'); i > 0 {
		return ticker[:i]
	}
	return ticker
}

// BuildRequest assembles the xAI request for a topic (exported for dry runs).
func (s *Scanner) BuildRequest(t Topic, m *kalshi.Market, settlementURLs []string, now time.Time) xai.Request {
	window := time.Duration(t.WindowMinutes) * time.Minute
	var mc signal.MarketContext
	if m != nil {
		mc = signal.MarketContext{
			Ticker: m.Ticker, Title: m.Title, RulesPrimary: m.RulesPrimary, RulesSecondary: m.RulesSecondary,
			YesBid: m.YesBid.Float(), YesAsk: m.YesAsk.Float(), CloseTime: m.CloseTime.Time, SettlementURLs: settlementURLs,
		}
	}
	tools := []xai.Tool{xai.XSearch(t.Handles, t.ExcludedHandles,
		now.Add(-window).UTC().Format("2006-01-02"), now.Add(24*time.Hour).UTC().Format("2006-01-02"), t.Images)}
	if len(t.WebDomains) > 0 {
		tools = append(tools, xai.WebSearch(t.WebDomains, nil))
	}
	store := false
	temp := 0.2
	req := xai.Request{
		Model:       s.Cfg.Model,
		Input:       []xai.Message{{Role: "system", Content: signal.SystemPrompt}, {Role: "user", Content: signal.UserPrompt(mc, t.Query, window, now)}},
		Tools:       tools,
		MaxTurns:    s.Cfg.MaxTurns,
		Store:       &store,
		Include:     []string{"no_inline_citations"},
		Text:        &xai.TextCfg{Format: &xai.TextFormat{Type: "json_schema", Name: "signal", Strict: true, Schema: json.RawMessage(signal.Schema)}},
		Temperature: &temp,
	}
	if strings.HasPrefix(s.Cfg.Model, "grok-4.3") {
		req.Reasoning = &xai.Reasoning{Effort: "none"}
	}
	return req
}

// ScanOnce runs one topic and returns the Signal.
func (s *Scanner) ScanOnce(ctx context.Context, t Topic) (*signal.Signal, error) {
	s.mu.Lock()
	s.rollBudgetLocked()
	over := s.spent >= s.Cfg.HourlyBudgetUSD
	s.mu.Unlock()
	if over {
		return nil, ErrBudget
	}

	now := time.Now()
	m, err := s.ResolveMarket(ctx, t)
	if err != nil {
		return nil, err
	}
	req := s.BuildRequest(t, m, s.settlementURLs(ctx, m), now)

	start := time.Now()
	resp, err := s.XAI.Create(ctx, req)
	if err != nil {
		return nil, err
	}
	lat := time.Since(start)
	cost := resp.EstimatedCostUSD()
	s.mu.Lock()
	s.spent += cost
	s.mu.Unlock()

	cls, perr := signal.Parse(resp.Text())
	sig := &signal.Signal{
		Time: now, Topic: t.ID, Query: t.Query, Model: resp.Model, LatencyMS: lat.Milliseconds(), CostUSD: cost,
		Classification: cls, Citations: resp.AllCitations(), ToolCalls: resp.ToolCalls(),
	}
	if m != nil {
		sig.Market.Ticker = m.Ticker
		sig.Market.Title = m.Title
		sig.Market.YesBid = m.YesBid.Float()
		sig.Market.YesAsk = m.YesAsk.Float()
		sig.Market.NoAsk = m.NoAsk.Float()
		if sig.Market.NoAsk == 0 && sig.Market.YesBid > 0 {
			sig.Market.NoAsk = 1 - sig.Market.YesBid
		}
		sig.Market.Volume24h = m.Volume24h.Float()
	}
	if perr != nil {
		sig.Summary = "PARSE ERROR: " + perr.Error()
		sig.ComputeID()
		return sig, perr
	}
	// Dedupe cited posts across scans.
	s.mu.Lock()
	for _, p := range sig.Posts {
		if _, ok := s.seen[p.URL]; !ok {
			s.seen[p.URL] = now
			sig.NewPosts++
		}
	}
	for u, ts := range s.seen {
		if now.Sub(ts) > 24*time.Hour {
			delete(s.seen, u)
		}
	}
	s.mu.Unlock()

	if m != nil && sig.Relevant && sig.EventDetected {
		if sig.Market.YesAsk > 0 {
			sig.EdgeYes = fees.EdgeYes(sig.Market.YesAsk, sig.PNew, s.Cfg.FeeMultiplier)
		}
		if sig.Market.NoAsk > 0 {
			sig.EdgeNo = fees.EdgeNo(sig.Market.NoAsk, sig.PNew, s.Cfg.FeeMultiplier)
		}
	}
	sig.Tradable = sig.Relevant && sig.EventDetected && !sig.IsRumor && !sig.AlreadyPriced && len(sig.Posts) > 0
	sig.ComputeID()
	return sig, nil
}

// Run loops every enabled topic on its interval until ctx ends, sending
// signals (and parse-error signals) to out. It closes out on return.
func (s *Scanner) Run(ctx context.Context, out chan<- *signal.Signal) {
	defer close(out)
	var wg sync.WaitGroup
	for _, t := range s.Cfg.Topics {
		if t.Disabled || t.Query == "" {
			continue
		}
		wg.Add(1)
		go func(t Topic) {
			defer wg.Done()
			// Stagger start so topics don't fire together.
			jitter := time.Duration(rand.Int63n(int64(5 * time.Second)))
			select {
			case <-ctx.Done():
				return
			case <-time.After(jitter):
			}
			tick := time.NewTicker(time.Duration(t.IntervalSeconds) * time.Second)
			defer tick.Stop()
			for {
				cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
				sig, err := s.ScanOnce(cctx, t)
				cancel()
				switch {
				case errors.Is(err, ErrBudget):
					s.Log.Printf("topic=%s budget exhausted ($%.2f/h); sleeping", t.ID, s.Cfg.HourlyBudgetUSD)
				case err != nil && sig == nil:
					s.Log.Printf("topic=%s error: %v", t.ID, err)
				default:
					if err != nil {
						s.Log.Printf("topic=%s parse error: %v", t.ID, err)
					}
					select {
					case out <- sig:
					case <-ctx.Done():
						return
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		}(t)
	}
	wg.Wait()
}
