package kalshi

import (
	"encoding/json"
	"testing"
)

const sampleBook = `{"orderbook_fp":{"no_dollars":[["0.8200","80.00"],["0.8300","16.45"],["0.8400","820.10"]],"yes_dollars":[["0.1100","18.00"],["0.1400","7.00"],["0.1500","25.00"]]}}`

func TestOrderbookBestLevels(t *testing.T) {
	var resp struct {
		FP Orderbook `json:"orderbook_fp"`
	}
	if err := json.Unmarshal([]byte(sampleBook), &resp); err != nil {
		t.Fatal(err)
	}
	bid, bidSize := resp.FP.BestYesBid()
	ask, askSize := resp.FP.BestYesAsk()
	if bid != 0.15 || bidSize != 25 {
		t.Fatalf("best yes bid = %v x %v", bid, bidSize)
	}
	if ask < 0.1599 || ask > 0.1601 || askSize != 820.10 {
		t.Fatalf("best yes ask = %v x %v", ask, askSize)
	}
	cost, filled := resp.FP.DepthDollars(900)
	if filled != 900 {
		t.Fatalf("filled %v", filled)
	}
	// 820.10 @0.16 + 16.45 @0.17 + 63.45 @0.18
	want := 820.10*0.16 + 16.45*0.17 + 63.45*0.18
	if cost < want-1e-6 || cost > want+1e-6 {
		t.Fatalf("cost %v want %v", cost, want)
	}
}

func TestDecimalAcceptsNumbersAndNull(t *testing.T) {
	var v struct {
		A Decimal `json:"a"`
		B Decimal `json:"b"`
		C Decimal `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a":"0.4200","b":12.5,"c":null}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A.Float() != 0.42 || v.B.Float() != 12.5 || !v.C.IsZero() {
		t.Fatalf("got %+v", v)
	}
}

func TestMarketMidAndTime(t *testing.T) {
	var m Market
	err := json.Unmarshal([]byte(`{"ticker":"X","yes_bid_dollars":"0.1500","yes_ask_dollars":"0.1600","close_time":"2026-10-19T14:00:00Z","expiration_time":null}`), &m)
	if err != nil {
		t.Fatal(err)
	}
	if m.Mid() < 0.1549 || m.Mid() > 0.1551 {
		t.Fatalf("mid %v", m.Mid())
	}
	if m.CloseTime.IsZero() || !m.ExpirationTime.IsZero() {
		t.Fatalf("time parse: close=%v exp=%v", m.CloseTime, m.ExpirationTime)
	}
}
