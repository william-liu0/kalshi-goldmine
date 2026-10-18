// Package fees holds Kalshi fee math and fee-aware edge/sizing helpers.
//
// Fee schedule (July 2026 edition, kalshi.com/docs/kalshi-fee-schedule.pdf):
//
//	taker fee = 0.07   × M × C × P × (1−P)   dollars
//	maker fee = 0.0175 × M × C × P × (1−P)   dollars, with M = 0 on most series
//
// where M is the per-series multiplier (Series.FeeMultiplier), C contracts and
// P the YES price. Fees are rounded UP to $0.000001 per fill (docs.kalshi.com/
// getting_started/fee_rounding), not to the cent as older blog posts claim.
// Some index series (S&P, Nasdaq) use a 0.035 coefficient instead of 0.07.
package fees

import "math"

// TakerRate is the standard quadratic taker coefficient.
const TakerRate = 0.07

// MakerRate applies only where a series sets a non-zero maker multiplier.
const MakerRate = 0.0175

func roundUpMicro(x float64) float64 { return math.Ceil(x*1e6-1e-9) / 1e6 }

// TakerFee returns the dollar taker fee for `contracts` traded at YES price p.
func TakerFee(contracts, p, multiplier float64) float64 {
	if multiplier <= 0 {
		multiplier = 1
	}
	return roundUpMicro(TakerRate * multiplier * contracts * p * (1 - p))
}

// MakerFee returns the dollar maker fee; zero unless the series sets a maker multiplier.
func MakerFee(contracts, p, makerMultiplier float64) float64 {
	if makerMultiplier <= 0 {
		return 0
	}
	return roundUpMicro(MakerRate * makerMultiplier * contracts * p * (1 - p))
}

// FeePerContract is the un-rounded per-contract taker fee at price p.
func FeePerContract(p, multiplier float64) float64 {
	if multiplier <= 0 {
		multiplier = 1
	}
	return TakerRate * multiplier * p * (1 - p)
}

// EdgeBuy is the expected profit per contract when buying a side at `price`
// whose true probability of paying out is `probWin`, after the taker fee.
func EdgeBuy(price, probWin, multiplier float64) float64 {
	return probWin - price - FeePerContract(price, multiplier)
}

// EdgeYes: buy YES at yesAsk with true YES probability q.
func EdgeYes(yesAsk, q, multiplier float64) float64 { return EdgeBuy(yesAsk, q, multiplier) }

// EdgeNo: buy NO at noAsk with true YES probability q.
func EdgeNo(noAsk, q, multiplier float64) float64 { return EdgeBuy(noAsk, 1-q, multiplier) }

// MinEdgeToTrade is the fee-adjusted minimum edge needed to break even at
// price p, plus a safety margin (e.g. 0.03) for estimation error.
func MinEdgeToTrade(p, multiplier, safety float64) float64 {
	return FeePerContract(p, multiplier) + safety
}

// Kelly returns the full-Kelly fraction of bankroll for buying a side at
// `price` with win probability `probWin`, using the fee-inclusive cost c:
//
//	f* = (q - c) / (1 - c),   c = price + fee(price)
//
// Zero means no trade.
func Kelly(price, probWin, multiplier float64) float64 {
	c := price + FeePerContract(price, multiplier)
	if c >= 1 || probWin <= c {
		return 0
	}
	return (probWin - c) / (1 - c)
}

// KellyYes / KellyNo are convenience wrappers around Kelly.
func KellyYes(yesAsk, q, multiplier float64) float64 { return Kelly(yesAsk, q, multiplier) }
func KellyNo(noAsk, q, multiplier float64) float64   { return Kelly(noAsk, 1-q, multiplier) }

// Size converts a fractional-Kelly stake into dollars and whole contracts.
func Size(bankroll, kellyFraction, fullKelly, price, maxDollars float64) (dollars float64, contracts int) {
	if fullKelly <= 0 || bankroll <= 0 || price <= 0 {
		return 0, 0
	}
	dollars = bankroll * kellyFraction * fullKelly
	if maxDollars > 0 && dollars > maxDollars {
		dollars = maxDollars
	}
	contracts = int(math.Floor(dollars / price))
	return dollars, contracts
}
