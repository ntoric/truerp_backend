package middleware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"truerp/utils"

	"github.com/gin-gonic/gin"
)

// Values hidden from callers without the matching permission. They are zeroed
// rather than removed so clients can keep formatting them; the update handlers
// ignore them from the same callers, so a saved form can't write the zero back.
var (
	// Stock values divide by quantity into the cost. Their names are common, so
	// they count as costs only on stock screens.
	stockValueFields = map[string]bool{
		"value": true, "total_value": true, "opening_value": true, "closing_value": true, "change_value": true,
		"opening_stock": true, "closing_stock": true, "stock_change": true, "cogs": true, "profit": true, "margin_pct": true,
	}
	costFields = map[string]bool{
		"cost_price": true, "purchase_price": true, "average_cost": true, "avg_cost": true,
		"unit_cost": true, "purchase_cost": true, "cost_amount": true, "stock_value": true, "inventory_value": true,
	}
	balanceFields = map[string]bool{"balance": true, "opening_balance": true}
	salaryFields  = map[string]bool{
		"salary": true, "bank_name": true, "account_number": true, "ifsc_code": true,
		"pan_number": true, "aadhar_number": true,
	}
)

// What a purchase cost or profit figure is for is already covered by the
// permissions of these screens.
var costVisiblePaths = []string{
	"/api/v1/purchase", "/api/v1/debit-notes", "/api/v1/accounting", "/api/v1/gst",
	"/api/v1/dashboard/daily-profit", "/api/v1/dashboard/billwise-profit", "/api/v1/dashboard/product-profit",
	"/api/v1/dashboard/invoice-profit", "/api/v1/dashboard/profit-loss",
}

var stockValuePaths = []string{
	"/api/v1/inventory", "/api/v1/warehouses", "/api/v1/dashboard/stock-report", "/api/v1/reports/inventory",
	"/api/v1/reports/products", "/api/v1/reports/categories",
}

type fieldMask struct{ cost, balance, salary, stockValue bool }

// costPermission is the permission that shows costs on a request. The POS has
// its own; it asks for its product list with ?for=pos.
func costPermission(a utils.Access, fullPath, purpose string) string {
	if strings.HasPrefix(fullPath, "/api/v1/pos/") ||
		(fullPath == "/api/v1/products" && purpose == "pos" && a.CanAny("pos.use")) {
		return "pos.cost_price"
	}
	return "products.cost_price"
}

func maskFor(a utils.Access, fullPath, purpose string) fieldMask {
	m := fieldMask{
		cost:    !a.CanAny(costPermission(a, fullPath, purpose)),
		balance: !a.CanAny("parties.balances"),
		salary:  !a.CanAny("staff.salary"),
	}
	for _, p := range costVisiblePaths {
		m.cost = m.cost && !strings.HasPrefix(fullPath, p)
	}
	for _, p := range stockValuePaths {
		m.stockValue = m.stockValue || (m.cost && strings.HasPrefix(fullPath, p))
	}
	// Payroll screens are about salaries and have their own permissions.
	// So does My Work, which only ever shows the caller's own.
	m.salary = m.salary && !strings.HasPrefix(fullPath, "/api/v1/payroll") && !strings.HasPrefix(fullPath, "/api/v1/my-work")
	return m
}

func (m fieldMask) any() bool { return m.cost || m.balance || m.salary }

// apply zeroes hidden fields in place and reports whether it changed anything.
func (m fieldMask) apply(v interface{}) bool {
	changed := false
	switch t := v.(type) {
	case []interface{}:
		for _, e := range t {
			changed = m.apply(e) || changed
		}
	case map[string]interface{}:
		_, isParty := t["party_type"]
		_, isStaff := t["salary_type"]
		_, isMovement := t["unit_cost"]
		for k, e := range t {
			// POS drafts keep their cart as a JSON string.
			if s, ok := e.(string); ok && k == "cart_data" {
				masked, err := m.applyString(s)
				if err != nil {
					masked = "[]" // never pass unchecked data through
				}
				changed = changed || masked != s
				t[k] = masked
				continue
			}
			hide := (m.cost && costFields[k]) || (m.balance && isParty && balanceFields[k]) || (m.salary && isStaff && salaryFields[k]) ||
				(m.stockValue && (stockValueFields[k] || (isMovement && k == "total")))
			if !hide {
				changed = m.apply(e) || changed
				continue
			}
			switch e.(type) {
			case json.Number:
				t[k] = json.Number("0")
			case string:
				t[k] = ""
			default:
				continue
			}
			changed = true
		}
	}
	return changed
}

// applyString masks a JSON document held in a string.
func (m fieldMask) applyString(s string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	if !m.apply(v) {
		return s, nil
	}
	out, err := json.Marshal(v)
	return string(out), err
}

type maskingWriter struct {
	gin.ResponseWriter
	mask    fieldMask
	buf     bytes.Buffer
	decided bool
	masking bool
}

func (w *maskingWriter) decide() {
	if !w.decided {
		w.decided = true
		w.masking = strings.HasPrefix(w.Header().Get("Content-Type"), "application/json")
	}
}

func (w *maskingWriter) Write(b []byte) (int, error) {
	if w.decide(); w.masking {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *maskingWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// flush sends the buffered JSON with hidden fields zeroed.
func (w *maskingWriter) flush() {
	if w.buf.Len() == 0 {
		return
	}
	body := w.buf.Bytes()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		// Never pass unchecked data through.
		w.ResponseWriter.WriteHeader(http.StatusInternalServerError)
		_, _ = w.ResponseWriter.Write([]byte(`{"error":"Failed to prepare response"}`))
		return
	}
	if w.mask.apply(v) {
		var out bytes.Buffer
		enc := json.NewEncoder(&out)
		if err := enc.Encode(v); err == nil {
			body = out.Bytes()
		}
		w.Header().Del("Content-Length")
	}
	_, _ = w.ResponseWriter.Write(body)
}

// maskFields wraps the response writer when the caller may not see some
// fields. Call the returned function after the handlers have run.
func maskFields(c *gin.Context, a utils.Access) func() {
	m := maskFor(a, c.FullPath(), c.Query("for"))
	if a.All || !m.any() {
		return func() {}
	}
	w := &maskingWriter{ResponseWriter: c.Writer, mask: m}
	c.Writer = w
	return func() {
		w.flush()
		c.Writer = w.ResponseWriter
	}
}
