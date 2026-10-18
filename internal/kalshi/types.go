// Package kalshi is a minimal client for the Kalshi Trade API v2.
//
// Shapes below were verified live against api.elections.kalshi.com on
// 2026-10-18. Prices, sizes, volumes and open interest now arrive as
// fixed-point decimal strings ("0.1600", "25.00") in *_dollars / *_fp fields;
// the legacy integer-cent fields (yes_bid, volume, ...) are returned as null.
package kalshi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Decimal is a fixed-point decimal string as returned by Kalshi ("0.8400").
type Decimal string

// Float parses the decimal; empty or malformed values yield 0.
func (d Decimal) Float() float64 {
	s := strings.TrimSpace(string(d))
	if s == "" {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// IsZero reports whether the value is empty or parses to zero.
func (d Decimal) IsZero() bool { return d.Float() == 0 }

// UnmarshalJSON accepts a JSON string, number or null.
func (d *Decimal) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" {
		*d = ""
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*d = Decimal(v)
		return nil
	}
	*d = Decimal(s)
	return nil
}

// Time tolerates null, "" and RFC3339 (with or without fractional seconds).
type Time struct{ time.Time }

func (t *Time) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		t.Time = time.Time{}
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z0700"} {
		if v, err := time.Parse(layout, s); err == nil {
			t.Time = v
			return nil
		}
	}
	return fmt.Errorf("kalshi: cannot parse time %q", s)
}

func (t Time) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(t.Time.Format(time.RFC3339Nano))
}

// Market is a single binary contract.
type Market struct {
	Ticker         string `json:"ticker"`
	EventTicker    string `json:"event_ticker"`
	Title          string `json:"title"`
	YesSubTitle    string `json:"yes_sub_title"`
	NoSubTitle     string `json:"no_sub_title"`
	Status         string `json:"status"` // active | closed | settled | ...
	MarketType     string `json:"market_type"`
	Result         string `json:"result"` // "" | yes | no
	RulesPrimary   string `json:"rules_primary"`
	RulesSecondary string `json:"rules_secondary"`

	YesBid        Decimal `json:"yes_bid_dollars"`
	YesAsk        Decimal `json:"yes_ask_dollars"`
	NoBid         Decimal `json:"no_bid_dollars"`
	NoAsk         Decimal `json:"no_ask_dollars"`
	LastPrice     Decimal `json:"last_price_dollars"`
	PreviousPrice Decimal `json:"previous_price_dollars"`
	YesBidSize    Decimal `json:"yes_bid_size_fp"`
	YesAskSize    Decimal `json:"yes_ask_size_fp"`
	Volume        Decimal `json:"volume_fp"`
	Volume24h     Decimal `json:"volume_24h_fp"`
	OpenInterest  Decimal `json:"open_interest_fp"`
	Notional      Decimal `json:"notional_value_dollars"`

	OpenTime               Time `json:"open_time"`
	CloseTime              Time `json:"close_time"`
	ExpirationTime         Time `json:"expiration_time"`
	ExpectedExpirationTime Time `json:"expected_expiration_time"`
	CanCloseEarly          bool `json:"can_close_early"`
	SettlementTimerSeconds int  `json:"settlement_timer_seconds"`

	PriceLevelStructure string       `json:"price_level_structure"` // e.g. linear_cent
	PriceRanges         []PriceRange `json:"price_ranges"`
	StrikeType          string       `json:"strike_type"`
	FloorStrike         *float64     `json:"floor_strike,omitempty"`
	CapStrike           *float64     `json:"cap_strike,omitempty"`
}

// PriceRange describes the allowed tick structure for a market.
type PriceRange struct {
	Start Decimal `json:"start"`
	End   Decimal `json:"end"`
	Step  Decimal `json:"step"`
}

// Mid returns the YES mid price in [0,1], falling back to last trade.
func (m Market) Mid() float64 {
	b, a := m.YesBid.Float(), m.YesAsk.Float()
	switch {
	case b > 0 && a > 0:
		return (a + b) / 2
	case a > 0:
		return a
	case b > 0:
		return b
	default:
		return m.LastPrice.Float()
	}
}

// Spread returns ask-bid in dollars (0 if one side is missing).
func (m Market) Spread() float64 {
	b, a := m.YesBid.Float(), m.YesAsk.Float()
	if b > 0 && a > 0 {
		return a - b
	}
	return 0
}

// Event groups markets (often mutually exclusive outcomes of one question).
type Event struct {
	EventTicker       string   `json:"event_ticker"`
	SeriesTicker      string   `json:"series_ticker"`
	Title             string   `json:"title"`
	SubTitle          string   `json:"sub_title"`
	Category          string   `json:"category"`
	MutuallyExclusive bool     `json:"mutually_exclusive"`
	StrikeDate        Time     `json:"strike_date"`
	Markets           []Market `json:"markets,omitempty"`
}

// Series is the recurring template a market belongs to; it carries the fee
// schedule and settlement sources.
type Series struct {
	Ticker            string             `json:"ticker"`
	Title             string             `json:"title"`
	Category          string             `json:"category"`
	Frequency         string             `json:"frequency"`
	FeeType           string             `json:"fee_type"`       // "quadratic" observed for all sampled series
	FeeMultiplier     float64            `json:"fee_multiplier"` // 1 observed
	SettlementSources []SettlementSource `json:"settlement_sources"`
	ContractURL       string             `json:"contract_url"`
	Tags              []string           `json:"tags"`
}

type SettlementSource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Level is one resting price level: [price_dollars, size_contracts].
type Level struct {
	Price Decimal
	Size  Decimal
}

func (l *Level) UnmarshalJSON(b []byte) error {
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	if len(arr) != 2 {
		return fmt.Errorf("kalshi: orderbook level has %d elements, want 2", len(arr))
	}
	parse := func(raw json.RawMessage) (Decimal, error) {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return Decimal(s), nil
		}
		var f float64
		if err := json.Unmarshal(raw, &f); err != nil {
			return "", err
		}
		return Decimal(strconv.FormatFloat(f, 'f', -1, 64)), nil
	}
	var err error
	if l.Price, err = parse(arr[0]); err != nil {
		return err
	}
	l.Size, err = parse(arr[1])
	return err
}

// Orderbook holds resting BIDS on each side. Kalshi publishes only bids:
// a resting NO bid at 0.84 is the same order as a YES ask at 0.16.
// Levels are sorted ascending by price, so the best bid is the last element.
type Orderbook struct {
	Yes []Level `json:"yes_dollars"`
	No  []Level `json:"no_dollars"`
}

// BestYesBid returns the highest resting YES bid (price, size).
func (o Orderbook) BestYesBid() (float64, float64) { return best(o.Yes) }

// BestYesAsk derives the lowest YES ask from the highest NO bid.
func (o Orderbook) BestYesAsk() (float64, float64) {
	p, s := best(o.No)
	if p == 0 {
		return 0, 0
	}
	return 1 - p, s
}

func best(levels []Level) (float64, float64) {
	bp, bs := 0.0, 0.0
	for _, l := range levels {
		if p := l.Price.Float(); p > bp {
			bp, bs = p, l.Size.Float()
		}
	}
	return bp, bs
}

// DepthDollars returns the dollar cost of lifting `contracts` YES contracts at
// the current implied asks, and how many could actually be filled.
func (o Orderbook) DepthDollars(contracts float64) (cost, filled float64) {
	// NO bids ascending → implied YES asks descending; walk from cheapest ask.
	for i := len(o.No) - 1; i >= 0 && filled < contracts; i-- {
		ask := 1 - o.No[i].Price.Float()
		size := o.No[i].Size.Float()
		take := size
		if filled+take > contracts {
			take = contracts - filled
		}
		cost += take * ask
		filled += take
	}
	return cost, filled
}

// Trade is a public print.
type Trade struct {
	TradeID     string  `json:"trade_id"`
	Ticker      string  `json:"ticker"`
	CreatedTime Time    `json:"created_time"`
	YesPrice    Decimal `json:"yes_price_dollars"`
	NoPrice     Decimal `json:"no_price_dollars"`
	Count       Decimal `json:"count_fp"`
	TakerSide   string  `json:"taker_side"`
}

// OHLC in dollars for one candle component.
type OHLC struct {
	Open     Decimal `json:"open_dollars"`
	High     Decimal `json:"high_dollars"`
	Low      Decimal `json:"low_dollars"`
	Close    Decimal `json:"close_dollars"`
	Mean     Decimal `json:"mean_dollars"`
	Previous Decimal `json:"previous_dollars"`
}

type Candlestick struct {
	EndPeriodTS  int64   `json:"end_period_ts"`
	Price        OHLC    `json:"price"`
	YesBid       OHLC    `json:"yes_bid"`
	YesAsk       OHLC    `json:"yes_ask"`
	Volume       Decimal `json:"volume_fp"`
	OpenInterest Decimal `json:"open_interest_fp"`
}

type ExchangeStatus struct {
	ExchangeActive bool `json:"exchange_active"`
	TradingActive  bool `json:"trading_active"`
	Indexes        []struct {
		Description    string `json:"description"`
		ExchangeIndex  int    `json:"exchange_index"`
		TradingActive  bool   `json:"trading_active"`
		ExchangeActive bool   `json:"exchange_active"`
	} `json:"exchange_index_statuses"`
}

// Balance is the authenticated account balance (GET /portfolio/balance;
// note this endpoint has its own 1 request/second bucket).
type Balance struct {
	BalanceDollars        Decimal `json:"balance_dollars"`
	PortfolioValueDollars Decimal `json:"portfolio_value_dollars"`
	BalanceCents          int64   `json:"balance"`         // legacy integer cents
	PortfolioValueCents   int64   `json:"portfolio_value"` // legacy integer cents
	UpdatedTS             int64   `json:"updated_ts"`
}

// Time-in-force values for OrderRequest.
const (
	TIFGoodTillCanceled  = "good_till_canceled"
	TIFImmediateOrCancel = "immediate_or_cancel"
	TIFFillOrKill        = "fill_or_kill"
)

// Self-trade-prevention values for OrderRequest.
const (
	STPTakerAtCross = "taker_at_cross" // cancel the incoming order, keep partial fills
	STPMaker        = "maker"          // cancel the resting order and continue
)

// OrderRequest is the body for Create Order V2: POST /portfolio/events/orders.
//
// Kalshi runs a single YES-leg book: side "bid" buys YES (= sells NO) and
// side "ask" sells YES (= buys NO at 1 − price). Price is always the YES
// price in dollars and must sit on the market's price_ranges grid.
// The legacy /portfolio/orders mutation endpoints return HTTP 410.
type OrderRequest struct {
	Ticker                  string `json:"ticker"`
	Side                    string `json:"side"`  // bid | ask
	Count                   string `json:"count"` // fixed-point contracts, e.g. "10" or "0.50"
	Price                   string `json:"price"` // YES price in dollars, e.g. "0.4200"
	TimeInForce             string `json:"time_in_force"`
	SelfTradePreventionType string `json:"self_trade_prevention_type"`
	ClientOrderID           string `json:"client_order_id,omitempty"` // duplicate -> HTTP 409
	ExpirationTime          int64  `json:"expiration_time,omitempty"` // unix SECONDS, GTC only
	PostOnly                bool   `json:"post_only,omitempty"`
	CancelOrderOnPause      bool   `json:"cancel_order_on_pause,omitempty"`
	ReduceOnly              bool   `json:"reduce_only,omitempty"` // IOC only
	OrderGroupID            string `json:"order_group_id,omitempty"`
	Subaccount              string `json:"subaccount,omitempty"`
}

// NewLimitOrder builds a V2 limit order. buyYes=true rests a YES bid at
// yesPrice; buyYes=false rests a YES ask (i.e. buys NO) at yesPrice.
func NewLimitOrder(ticker string, buyYes bool, contracts, yesPrice float64, tif, clientOrderID string) OrderRequest {
	side := "ask"
	if buyYes {
		side = "bid"
	}
	if tif == "" {
		tif = TIFGoodTillCanceled
	}
	return OrderRequest{
		Ticker:                  ticker,
		Side:                    side,
		Count:                   strconv.FormatFloat(contracts, 'f', 2, 64),
		Price:                   strconv.FormatFloat(yesPrice, 'f', 4, 64),
		TimeInForce:             tif,
		SelfTradePreventionType: STPTakerAtCross,
		ClientOrderID:           clientOrderID,
		CancelOrderOnPause:      true,
	}
}

// OrderResponse is the 201 body from Create Order V2.
type OrderResponse struct {
	OrderID          string  `json:"order_id"`
	FillCount        Decimal `json:"fill_count"`
	RemainingCount   Decimal `json:"remaining_count"`
	AverageFillPrice Decimal `json:"average_fill_price"`
	AverageFeePaid   Decimal `json:"average_fee_paid"`
	TsMs             int64   `json:"ts_ms"`
}

// Order is a record from GET /portfolio/orders.
type Order struct {
	OrderID        string  `json:"order_id"`
	ClientOrderID  string  `json:"client_order_id"`
	Ticker         string  `json:"ticker"`
	Status         string  `json:"status"` // resting | canceled | executed
	OutcomeSide    string  `json:"outcome_side"`
	BookSide       string  `json:"book_side"`
	YesPrice       Decimal `json:"yes_price_dollars"`
	NoPrice        Decimal `json:"no_price_dollars"`
	InitialCount   Decimal `json:"initial_count_fp"`
	RemainingCount Decimal `json:"remaining_count_fp"`
	FillCount      Decimal `json:"fill_count_fp"`
	TakerFees      Decimal `json:"taker_fees_dollars"`
	MakerFees      Decimal `json:"maker_fees_dollars"`
	CreatedTime    Time    `json:"created_time"`
	ExpirationTime Time    `json:"expiration_time"`
}

// Position: position_fp is negative for NO, positive for YES.
type Position struct {
	Ticker         string  `json:"ticker"`
	PositionFP     Decimal `json:"position_fp"`
	MarketExposure Decimal `json:"market_exposure_dollars"`
	RealizedPnL    Decimal `json:"realized_pnl_dollars"`
	FeesPaid       Decimal `json:"fees_paid_dollars"`
	RestingOrders  int     `json:"resting_orders_count"`
}
