package fees

import (
	"math"
	"testing"
)

func TestTakerFeeSymmetricAndRoundsUp(t *testing.T) {
	// 100 contracts at 0.50: 0.07*100*0.25 = 1.75
	if got := TakerFee(100, 0.50, 1); math.Abs(got-1.75) > 1e-9 {
		t.Fatalf("fee at 0.50 = %v, want 1.75", got)
	}
	if TakerFee(100, 0.30, 1) != TakerFee(100, 0.70, 1) {
		t.Fatal("fee should be symmetric in p")
	}
	// 1 contract at 0.99: 0.07*0.0099 = 0.000693 -> micro-dollar rounding keeps it.
	if got := TakerFee(1, 0.99, 1); math.Abs(got-0.000693) > 1e-9 {
		t.Fatalf("fee at 0.99 = %v, want 0.000693", got)
	}
	if MakerFee(100, 0.5, 0) != 0 {
		t.Fatal("maker fee should be zero with zero multiplier")
	}
}

func TestKellyNoTradeWithoutEdge(t *testing.T) {
	if KellyYes(0.60, 0.60, 1) != 0 {
		t.Fatal("no edge should give zero Kelly")
	}
	f := KellyYes(0.50, 0.60, 1)
	// c = 0.5175 ; f = (0.6-0.5175)/(0.4825) = 0.171
	if math.Abs(f-0.171) > 0.002 {
		t.Fatalf("kelly = %v, want ~0.171", f)
	}
	// Agent table: p=0.95, q=0.985 -> full Kelly ~0.679
	if f := KellyYes(0.95, 0.985, 1); math.Abs(f-0.679) > 0.003 {
		t.Fatalf("kelly at 0.95 = %v, want ~0.679", f)
	}
}

func TestEdgeNoMirrorsYes(t *testing.T) {
	// YES ask 0.30, NO ask 0.72, q = 0.20 -> NO wins with 0.80.
	e := EdgeNo(0.72, 0.20, 1)
	want := 0.80 - 0.72 - FeePerContract(0.72, 1)
	if math.Abs(e-want) > 1e-12 {
		t.Fatalf("EdgeNo = %v, want %v", e, want)
	}
}
