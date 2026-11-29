package controllers

import (
	"strings"
	"testing"
	"time"

	"truerp/models"
	"truerp/utils"
)

func TestRenderPurchaseBillThermal(t *testing.T) {
	prev := utils.DB
	utils.DB = nil
	defer func() { utils.DB = prev }()

	bill := models.PurchaseBill{
		BillNumber:      "PB-0042",
		BillDate:        time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC),
		Status:          "partial",
		Party:           models.Party{Name: "Acme Supplies", Phone: "9876543210"},
		SubTotal:        1000,
		TaxTotal:        180,
		InvoiceDiscount: 50,
		TotalAmount:     1130,
		PaidAmount:      500,
		BalanceDue:      630,
		Items: []models.PurchaseBillItem{
			{Description: "Widget", Quantity: 10, Unit: "PCS", UnitPrice: 100, Total: 1180},
		},
	}

	for _, size := range []string{"2inch", "3inch"} {
		out := renderPurchaseBillThermal(bill, models.Business{Name: "My Shop"}, size)
		cols := thermalCols(size)
		for _, want := range []string{"PURCHASE INVOICE", "PB-0042", "03-11-2026", "Supplier: Acme Supplies", "Widget", "1130.00", "630.00", "PARTIAL"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q in:\n%s", size, want, out)
			}
		}
		for _, line := range strings.Split(out, "\n") {
			plain := strings.NewReplacer("@C@", "", "@B@", "", "@N@", "").Replace(line)
			if n := len([]rune(plain)); n > cols {
				t.Errorf("%s: line exceeds %d cols (%d): %q", size, cols, n, plain)
			}
		}
	}
}
