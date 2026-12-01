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
	costFields = map[string]bool{
		"cost_price": true, "purchase_price": true, "average_cost": true, "avg_cost": true,
		"unit_cost": true, "purchase_cost": true, "cost_amount": true, "stock_value": true,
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

type fieldMask struct{ cost, balance, salary bool }

func maskFor(a utils.Access, fullPath string) fieldMask {
	m := fieldMask{
		cost:    !a.CanAny("products.cost_price"),
		balance: !a.CanAny("parties.balances"),
		salary:  !a.CanAny("staff.salary"),
	}
	for _, p := range costVisiblePaths {
		m.cost = m.cost && !strings.HasPrefix(fullPath, p)
	}
	// Payroll screens are about salaries and have their own permissions.
	m.salary = m.salary && !strings.HasPrefix(fullPath, "/api/v1/payroll")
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
		for k, e := range t {
			hide := (m.cost && costFields[k]) || (m.balance && isParty && balanceFields[k]) || (m.salary && isStaff && salaryFields[k])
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
	m := maskFor(a, c.FullPath())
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
