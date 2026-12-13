package models

import (
	"math"

	"gorm.io/gorm"
)

// stockQtyScale is the precision stock quantities are kept at (6 decimals:
// well past any weight/volume unit the app sells in).
const stockQtyScale = 1e6

// RoundStockQty drops binary floating-point residue from a stock quantity.
// Quantities are numeric in Postgres but are read into float64 and adjusted in
// Go (e.g. 100 - 84 - 0.6 - 15.4 = -1.7763568394002505e-15); without rounding
// that residue is written back and shows up as a tiny negative stock.
func RoundStockQty(v float64) float64 {
	r := math.Round(v*stockQtyScale) / stockQtyScale
	if r == 0 {
		return 0 // normalise -0
	}
	return r
}

// BeforeSave keeps every InventoryStock write free of float residue,
// whichever code path computed the quantities.
func (s *InventoryStock) BeforeSave(*gorm.DB) error {
	s.Quantity = RoundStockQty(s.Quantity)
	s.InitialQuantity = RoundStockQty(s.InitialQuantity)
	s.ReservedQty = RoundStockQty(s.ReservedQty)
	s.AvailableQty = RoundStockQty(s.AvailableQty)
	return nil
}

// BeforeSave rounds snapshot quantities; rebuildStockSnapshots sums them in Go.
func (s *StockDailySnapshot) BeforeSave(*gorm.DB) error {
	s.OpeningQty = RoundStockQty(s.OpeningQty)
	s.InQty = RoundStockQty(s.InQty)
	s.OutQty = RoundStockQty(s.OutQty)
	s.ClosingQty = RoundStockQty(s.ClosingQty)
	return nil
}
