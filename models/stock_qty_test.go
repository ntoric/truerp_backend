package models

import "testing"

func TestRoundStockQty(t *testing.T) {
	// The ledger from the bug report: 100 in, then sales/consumption summing to 100.
	q := 100.0
	for _, out := range []float64{5, 2, 3, 1, 2, 6, 3, 4, 5, 3, 2, 1, 3, 3, 3, 4, 3, 3, 2, 3, 2, 4, 6, 3, 2, 2, 1, 0.6, 3, 15.4} {
		q -= out
	}
	if q == 0 {
		t.Fatalf("expected float residue in raw arithmetic, got exact 0")
	}
	cases := map[float64]float64{
		q:                     0,
		0.8999999999999999:    0.9,
		0.7500000000000001:    0.75,
		-0.009999999999999967: -0.01,
		1.2345:                1.2345,
		-1e-12:                0,
	}
	for in, want := range cases {
		if got := RoundStockQty(in); got != want {
			t.Errorf("RoundStockQty(%v) = %v, want %v", in, got, want)
		}
	}
	if got := RoundStockQty(-1e-12); 1/got < 0 {
		t.Errorf("RoundStockQty should not return negative zero")
	}
}

func TestInventoryStockBeforeSaveRounds(t *testing.T) {
	s := InventoryStock{Quantity: 0.1 + 0.2, AvailableQty: -1.7763568394002505e-15, ReservedQty: 0.30000000000000004, InitialQuantity: 100}
	_ = s.BeforeSave(nil)
	if s.Quantity != 0.3 || s.AvailableQty != 0 || s.ReservedQty != 0.3 || s.InitialQuantity != 100 {
		t.Fatalf("unexpected rounding: %+v", s)
	}
}
