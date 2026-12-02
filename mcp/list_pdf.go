package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

// export_list_pdf renders any supported list (products, categories, parties,
// invoices, bills, payments, expenses, …) as a table PDF. Rows are fetched
// through the same REST list endpoint the matching list_* tool uses, with the
// caller's token, so permissions, store scoping and filters behave the same.

func init() {
	nativeTools["export_list_pdf"] = exportListPDFTool
}

const (
	listPDFPageSize   = 500
	listPDFDefaultMax = 2000
	listPDFHardMax    = 10000
)

type colKind string

const (
	colText    colKind = "text"
	colMoney   colKind = "money"
	colNumber  colKind = "number"
	colDate    colKind = "date"
	colBool    colKind = "bool"
	colSelfRef colKind = "selfref" // id of another row in the same list → its name
)

type listColumn struct {
	Field  string // dot path into the row, e.g. "party.name"
	Header string
	Kind   colKind
	Weight float64 // relative width
	Total  bool    // add to the totals row
}

type listEntity struct {
	Title    string
	Path     string
	Key      string // array key in the response
	Filters  []string
	Columns  []listColumn
	Sort     func(rows []map[string]any) // optional client-side order
	FileStem string
}

func col(field, header string, kind colKind, weight float64) listColumn {
	return listColumn{Field: field, Header: header, Kind: kind, Weight: weight}
}

func withTotal(c listColumn) listColumn { c.Total = true; return c }

var listEntities = map[string]listEntity{
	"products": {Title: "Products", Path: "/api/v1/products", Key: "products", Filters: []string{"search", "category", "unit"}, Columns: []listColumn{
		col("name", "Name", colText, 3), col("item_code", "Item code", colText, 1.4), col("category", "Category", colText, 1.6),
		col("unit", "Unit", colText, 0.8), col("hsn_code", "HSN", colText, 1), col("tax_rate", "GST %", colNumber, 0.8),
		col("purchase_price", "Purchase price", colMoney, 1.3), col("sale_price", "Sale price", colMoney, 1.3), col("mrp", "MRP", colMoney, 1.2),
	}},
	"categories": {Title: "Product categories", Path: "/api/v1/categories", Key: "categories", Filters: []string{"search"}, Columns: []listColumn{
		col("name", "Name", colText, 2), col("parent_id", "Parent", colSelfRef, 2), col("description", "Description", colText, 4), col("is_active", "Active", colBool, 0.8),
	}, Sort: sortBy("name")},
	"expense_categories": {Title: "Expense categories", Path: "/api/v1/expense-categories", Key: "categories", Columns: []listColumn{
		col("name", "Name", colText, 2), col("description", "Description", colText, 4), col("is_active", "Active", colBool, 0.8),
	}, Sort: sortBy("name")},
	"parties": {Title: "Parties", Path: "/api/v1/parties", Key: "parties", Filters: []string{"search", "category", "party_type"}, Columns: []listColumn{
		col("name", "Name", colText, 2.6), col("party_type", "Type", colText, 0.9), col("phone", "Phone", colText, 1.2), col("gstin", "GSTIN", colText, 1.6),
		col("city", "City", colText, 1.1), col("category", "Category", colText, 1.1), withTotal(col("balance", "Balance", colMoney, 1.3)),
	}},
	"invoices": {Title: "Sales invoices", Path: "/api/v1/invoices", Key: "invoices", Filters: []string{"status", "party_id", "payment_mode", "search", "from", "to", "sort", "order"}, Columns: []listColumn{
		col("invoice_number", "Invoice no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.6), col("status", "Status", colText, 1),
		withTotal(col("total_amount", "Total", colMoney, 1.3)), withTotal(col("amount_paid", "Paid", colMoney, 1.3)),
	}},
	"quotations": {Title: "Quotations", Path: "/api/v1/quotations", Key: "quotations", Filters: []string{"party_id", "status", "search", "from", "to"}, Columns: []listColumn{
		col("quotation_number", "Quotation no.", colText, 1.3), col("date", "Date", colDate, 1), col("valid_until", "Valid until", colDate, 1),
		col("party.name", "Party", colText, 2.6), col("status", "Status", colText, 1), withTotal(col("total_amount", "Total", colMoney, 1.3)),
	}},
	"sales_returns": {Title: "Sales returns", Path: "/api/v1/sales-returns", Key: "sales_returns", Filters: []string{"party_id", "status", "from_date", "to_date"}, Columns: []listColumn{
		col("return_number", "Return no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.4),
		col("invoice.invoice_number", "Invoice", colText, 1.2), col("status", "Status", colText, 1), withTotal(col("amount", "Amount", colMoney, 1.3)),
	}},
	"delivery_challans": {Title: "Delivery challans", Path: "/api/v1/delivery-challans", Key: "delivery_challans", Filters: []string{"party_id", "status", "from", "to"}, Columns: []listColumn{
		col("challan_number", "Challan no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.6), col("status", "Status", colText, 1),
		withTotal(col("total_quantity", "Qty", colNumber, 0.9)), withTotal(col("sub_total", "Value", colMoney, 1.3)),
	}},
	"purchase_bills": {Title: "Purchase bills", Path: "/api/v1/purchase/bills", Key: "bills", Filters: []string{"search", "party_id", "status", "payable", "from_date", "to_date", "sort", "order"}, Columns: []listColumn{
		col("bill_number", "Bill no.", colText, 1.3), col("bill_date", "Date", colDate, 1), col("party.name", "Vendor", colText, 2.4), col("status", "Status", colText, 1),
		withTotal(col("total_amount", "Total", colMoney, 1.3)), withTotal(col("paid_amount", "Paid", colMoney, 1.3)), withTotal(col("balance_due", "Due", colMoney, 1.3)),
	}},
	"purchase_orders": {Title: "Purchase orders", Path: "/api/v1/purchase/orders", Key: "orders", Filters: []string{"party_id", "status", "from_date", "to_date"}, Columns: []listColumn{
		col("order_number", "Order no.", colText, 1.3), col("order_date", "Date", colDate, 1), col("expected_date", "Expected", colDate, 1),
		col("party.name", "Vendor", colText, 2.4), col("status", "Status", colText, 1), withTotal(col("total_amount", "Total", colMoney, 1.3)),
	}},
	"purchase_returns": {Title: "Purchase returns", Path: "/api/v1/purchase-returns", Key: "purchase_returns", Filters: []string{"party_id", "status", "from_date", "to_date"}, Columns: []listColumn{
		col("return_number", "Return no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Vendor", colText, 2.4),
		col("purchase_bill.bill_number", "Bill", colText, 1.2), col("status", "Status", colText, 1), withTotal(col("amount", "Amount", colMoney, 1.3)),
	}},
	"payments_in": {Title: "Payments received", Path: "/api/v1/payments", Key: "payments", Filters: []string{"search", "invoice_id", "party_id", "mode", "from", "to"}, Columns: []listColumn{
		col("payment_in_number", "Receipt no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.4), col("mode", "Mode", colText, 0.9),
		col("reference", "Reference", colText, 1.3), col("status", "Status", colText, 0.9), withTotal(col("amount_received", "Amount", colMoney, 1.3)),
	}},
	"payments_out": {Title: "Payments made", Path: "/api/v1/payment-outs", Key: "payment_outs", Filters: []string{"search", "party_id", "purchase_bill_id", "invoice_id", "mode", "from", "to"}, Columns: []listColumn{
		col("payment_out_number", "Payment no.", colText, 1.3), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.4), col("mode", "Mode", colText, 0.9),
		col("reference", "Reference", colText, 1.3), col("status", "Status", colText, 0.9), withTotal(col("amount_paid", "Amount", colMoney, 1.3)),
	}},
	"credit_notes": {Title: "Credit notes", Path: "/api/v1/credit-notes", Key: "credit_notes", Filters: []string{"party_id", "invoice_id", "status", "from_date", "to_date"}, Columns: []listColumn{
		col("credit_note_number", "Credit note no.", colText, 1.4), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.4),
		col("reason", "Reason", colText, 1.8), col("status", "Status", colText, 0.9), withTotal(col("total_amount", "Amount", colMoney, 1.3)),
	}},
	"debit_notes": {Title: "Debit notes", Path: "/api/v1/debit-notes", Key: "debit_notes", Filters: []string{"party_id", "purchase_bill_id", "status", "from_date", "to_date"}, Columns: []listColumn{
		col("debit_note_number", "Debit note no.", colText, 1.4), col("date", "Date", colDate, 1), col("party.name", "Party", colText, 2.4),
		col("reason", "Reason", colText, 1.8), col("status", "Status", colText, 0.9), withTotal(col("total_amount", "Amount", colMoney, 1.3)),
	}},
	"expenses": {Title: "Expenses", Path: "/api/v1/expenses", Key: "expenses", Filters: []string{"search", "category", "from", "to"}, Columns: []listColumn{
		col("expense_number", "Expense no.", colText, 1.3), col("date", "Date", colDate, 1), col("category", "Category", colText, 1.5), col("vendor", "Vendor", colText, 1.6),
		col("description", "Description", colText, 2.2), col("payment_mode", "Mode", colText, 0.9), withTotal(col("amount", "Amount", colMoney, 1.3)),
	}},
	"bank_accounts": {Title: "Bank & cash accounts", Path: "/api/v1/cash-bank/accounts", Key: "accounts", Columns: []listColumn{
		col("account_name", "Account", colText, 2), col("bank_name", "Bank", colText, 1.8), col("account_number", "Account no.", colText, 1.6),
		col("account_type", "Type", colText, 1), withTotal(col("balance", "Balance", colMoney, 1.4)),
	}},
	"cash_transactions": {Title: "Cash & bank transactions", Path: "/api/v1/cash-bank/transactions", Key: "transactions", Filters: []string{"search", "account_id", "transaction_type", "unlinked", "start_date", "end_date"}, Columns: []listColumn{
		col("date", "Date", colDate, 1), col("account.account_name", "Account", colText, 1.6), col("transaction_type", "Type", colText, 1.1),
		col("description", "Description", colText, 2.6), col("reference", "Reference", colText, 1.2), col("amount", "Amount", colMoney, 1.3),
	}},
	"staff": {Title: "Staff", Path: "/api/v1/staff", Key: "staff", Filters: []string{"search"}, Columns: []listColumn{
		col("name", "Name", colText, 2.2), col("phone", "Phone", colText, 1.2), col("designation", "Designation", colText, 1.5), col("department", "Department", colText, 1.4),
		col("joining_date", "Joined", colDate, 1), col("salary", "Salary", colMoney, 1.2), col("is_active", "Active", colBool, 0.7),
	}},
	"warehouses": {Title: "Warehouses", Path: "/api/v1/warehouses", Key: "warehouses", Filters: []string{"is_active", "search"}, Columns: []listColumn{
		col("name", "Name", colText, 2), col("code", "Code", colText, 1), col("city", "City", colText, 1.3), col("contact_person", "Contact", colText, 1.5),
		col("contact_phone", "Phone", colText, 1.2), col("is_default", "Default", colBool, 0.8), col("is_active", "Active", colBool, 0.8),
	}},
}

// ListPDFEntities returns the supported entity names, sorted (for tests and
// the catalog's enum).
func ListPDFEntities() []string {
	out := make([]string, 0, len(listEntities))
	for k := range listEntities {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortBy(field string) func([]map[string]any) {
	return func(rows []map[string]any) {
		sort.SliceStable(rows, func(i, j int) bool {
			return strings.ToLower(str(rows[i][field])) < strings.ToLower(str(rows[j][field]))
		})
	}
}

// fieldValue follows a dot path ("party.name") into a decoded row.
func fieldValue(row map[string]any, path string) any {
	var cur any = row
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

// listRows extracts the row array from a list response and reports the
// total when the response is the paginated envelope.
func listRows(data any, key string) (rows []map[string]any, total int, paged bool) {
	v := decodeAny(data)
	var arr []any
	switch d := v.(type) {
	case []any:
		arr = d
	case map[string]any:
		if t, ok := d["total"]; ok {
			if n := jsNumber(t); !math.IsNaN(n) {
				total, paged = int(n), true
			}
		}
		if a, ok := d[key].([]any); ok {
			arr = a
		} else {
			for _, k := range []string{"data", "items", "results"} {
				if a, ok := d[k].([]any); ok {
					arr = a
					break
				}
			}
			if arr == nil {
				// Fall back to the only array in the envelope.
				for _, val := range d {
					if a, ok := val.([]any); ok {
						arr = a
						break
					}
				}
			}
		}
	}
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			rows = append(rows, m)
		}
	}
	return rows, total, paged
}

// fetchAllRows pages through a list endpoint until it has every row (or max).
func fetchAllRows(ctx context.Context, tc *toolContext, e listEntity, filters map[string]any, max int) ([]map[string]any, int, error) {
	var all []map[string]any
	for page := 1; ; page++ {
		q := map[string]any{}
		for k, v := range filters {
			q[k] = v
		}
		q["page"], q["per_page"] = page, listPDFPageSize
		data, err := tc.api.get(ctx, e.Path, q)
		if err != nil {
			return nil, 0, err
		}
		rows, total, paged := listRows(data, e.Key)
		all = append(all, rows...)
		if !paged {
			// Legacy shape: the endpoint returned every row at once.
			return capRows(all, max), len(all), nil
		}
		if len(rows) == 0 || len(all) >= total || len(all) >= max || len(rows) < listPDFPageSize {
			if total < len(all) {
				total = len(all)
			}
			return capRows(all, max), total, nil
		}
	}
}

func capRows(rows []map[string]any, max int) []map[string]any {
	if len(rows) > max {
		return rows[:max]
	}
	return rows
}

func humanize(field string) string {
	last := field[strings.LastIndex(field, ".")+1:]
	s := strings.ReplaceAll(last, "_", " ")
	if s == "" {
		return field
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// customColumns builds columns from the caller's field list, reusing the
// entity's definitions where they match and guessing the kind otherwise.
func customColumns(e listEntity, fields []string, rows []map[string]any) []listColumn {
	known := map[string]listColumn{}
	for _, c := range e.Columns {
		known[c.Field] = c
	}
	out := make([]listColumn, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if c, ok := known[f]; ok {
			out = append(out, c)
			continue
		}
		kind := colText
	guess:
		for _, r := range rows {
			v := fieldValue(r, f)
			if v == nil {
				continue
			}
			switch x := v.(type) {
			case json.Number, float64:
				kind = colNumber
				if strings.Contains(f, "amount") || strings.Contains(f, "price") || strings.Contains(f, "balance") || strings.Contains(f, "total") {
					kind = colMoney
				}
			case bool:
				kind = colBool
			case string:
				if len(x) >= 10 && x[4] == '-' && x[7] == '-' && (strings.HasSuffix(f, "date") || strings.HasSuffix(f, "_at") || f == "date") {
					kind = colDate
				}
			}
			break guess
		}
		w := 1.5
		if kind != colText {
			w = 1.1
		}
		out = append(out, listColumn{Field: f, Header: humanize(f), Kind: kind, Weight: w})
	}
	return out
}

func amount(v any) string {
	s := inr(v)
	return strings.TrimPrefix(strings.TrimPrefix(s, "-"), "₹") // sign re-added below
}

func formatCell(c listColumn, v any, names map[string]string) string {
	if v == nil {
		return ""
	}
	switch c.Kind {
	case colMoney:
		n := jsNumber(v)
		if math.IsNaN(n) {
			return str(v)
		}
		if n < 0 {
			return "-" + amount(v)
		}
		return amount(v)
	case colNumber:
		n := jsNumber(v)
		if math.IsNaN(n) {
			return str(v)
		}
		return trimNum(n)
	case colDate:
		d := day(v)
		if t, err := time.Parse("2006-01-02", d); err == nil {
			if t.Year() <= 1 {
				return ""
			}
			return t.Format("02-01-2006")
		}
		return d
	case colBool:
		if b, ok := v.(bool); ok {
			if b {
				return "Yes"
			}
			return "No"
		}
		return str(v)
	case colSelfRef:
		return names[str(v)]
	}
	switch x := v.(type) {
	case map[string]any, []any:
		return marshalPlain(x, false)
	}
	return str(v)
}

func trimNum(n float64) string {
	s := fmt.Sprintf("%.3f", n)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		return "0"
	}
	return s
}

type listPDFInput struct {
	business    string
	title       string
	subtitle    string
	columns     []listColumn
	rows        []map[string]any
	totalRows   int
	landscape   bool
	generatedAt time.Time
}

func renderListPDF(in listPDFInput) ([]byte, error) {
	orient := "P"
	if in.landscape {
		orient = "L"
	}
	pdf := fpdf.New(orient, "mm", "A4", "")
	tr := pdf.UnicodeTranslatorFromDescriptor("") // cp1252 for the core fonts
	pdf.SetMargins(10, 12, 10)
	pdf.SetAutoPageBreak(false, 12)
	pdf.AliasNbPages("")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-9)
		pdf.SetFont("Helvetica", "I", 7)
		pdf.SetTextColor(140, 140, 140)
		pdf.CellFormat(0, 4, tr(in.title+"  ·  generated "+in.generatedAt.Format("02-01-2006 15:04")), "", 0, "L", false, 0, "")
		l, _, _, _ := pdf.GetMargins()
		pdf.SetX(l)
		pdf.CellFormat(0, 4, fmt.Sprintf("Page %d of {nb}", pdf.PageNo()), "", 0, "R", false, 0, "")
	})

	pageW, pageH := pdf.GetPageSize()
	left, _, right, _ := pdf.GetMargins()
	usable := pageW - left - right
	var weightSum float64
	for _, c := range in.columns {
		weightSum += c.Weight
	}
	widths := make([]float64, len(in.columns))
	for i, c := range in.columns {
		widths[i] = usable * c.Weight / weightSum
	}
	align := func(c listColumn) string {
		switch c.Kind {
		case colMoney, colNumber:
			return "R"
		case colBool, colDate:
			return "C"
		}
		return "L"
	}
	fit := func(s string, w float64) string {
		s = tr(strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "₹", "Rs."))
		max := w - 2
		if pdf.GetStringWidth(s) <= max {
			return s
		}
		r := []rune(s)
		for len(r) > 0 && pdf.GetStringWidth(string(r)+"...") > max {
			r = r[:len(r)-1]
		}
		return string(r) + "..."
	}
	const rowH = 6.0
	header := func() {
		pdf.SetFont("Helvetica", "B", 8)
		pdf.SetFillColor(37, 64, 120)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetDrawColor(37, 64, 120)
		for i, c := range in.columns {
			h := c.Header
			if c.Kind == colMoney {
				h += " (Rs.)"
			}
			pdf.CellFormat(widths[i], rowH+1, fit(h, widths[i]), "1", 0, align(c), true, 0, "")
		}
		pdf.Ln(-1)
		pdf.SetFont("Helvetica", "", 8)
		pdf.SetTextColor(30, 30, 30)
		pdf.SetDrawColor(220, 224, 232)
	}

	pdf.AddPage()
	pdf.SetFont("Helvetica", "B", 15)
	pdf.SetTextColor(20, 20, 20)
	if in.business != "" {
		pdf.CellFormat(0, 7, tr(in.business), "", 1, "L", false, 0, "")
	}
	pdf.SetFont("Helvetica", "B", 12)
	pdf.CellFormat(0, 6, tr(in.title), "", 1, "L", false, 0, "")
	pdf.SetFont("Helvetica", "", 8)
	pdf.SetTextColor(90, 90, 90)
	count := fmt.Sprintf("%d records", len(in.rows))
	if in.totalRows > len(in.rows) {
		count = fmt.Sprintf("Showing %d of %d records (limit reached)", len(in.rows), in.totalRows)
	}
	meta := count + "   |   Generated " + in.generatedAt.Format("02-01-2006 15:04")
	if in.subtitle != "" {
		meta = in.subtitle + "   |   " + meta
	}
	pdf.MultiCell(0, 4.5, tr(meta), "", "L", false)
	pdf.Ln(2)

	names := map[string]string{}
	for _, r := range in.rows {
		names[str(r["id"])] = str(r["name"])
	}
	totals := make([]float64, len(in.columns))
	hasTotals := false
	for _, c := range in.columns {
		if c.Total {
			hasTotals = true
		}
	}

	header()
	if len(in.rows) == 0 {
		pdf.SetTextColor(120, 120, 120)
		pdf.CellFormat(usable, rowH+2, "No records match these filters.", "1", 1, "C", false, 0, "")
	}
	for n, r := range in.rows {
		if pdf.GetY()+rowH > pageH-14 {
			pdf.AddPage()
			header()
		}
		fill := n%2 == 1
		pdf.SetFillColor(244, 246, 250)
		for i, c := range in.columns {
			v := fieldValue(r, c.Field)
			if c.Total {
				if f := jsNumber(v); !math.IsNaN(f) {
					totals[i] += f
				}
			}
			pdf.CellFormat(widths[i], rowH, fit(formatCell(c, v, names), widths[i]), "B", 0, align(c), fill, 0, "")
		}
		pdf.Ln(-1)
	}
	if hasTotals && len(in.rows) > 0 {
		if pdf.GetY()+rowH+1 > pageH-14 {
			pdf.AddPage()
			header()
		}
		pdf.SetFont("Helvetica", "B", 8)
		pdf.SetFillColor(228, 233, 243)
		labelled := false
		for i, c := range in.columns {
			s := ""
			if c.Total {
				s = formatCell(listColumn{Kind: c.Kind}, totals[i], nil)
			} else if !labelled {
				s, labelled = "Total", true
			}
			pdf.CellFormat(widths[i], rowH+1, fit(s, widths[i]), "T", 0, align(c), true, 0, "")
		}
		pdf.Ln(-1)
	}

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func exportListPDFTool(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
	delivery := takeDelivery(args)
	name := strings.TrimSpace(str(args["entity"]))
	e, ok := listEntities[name]
	if !ok {
		return errorResult(fmt.Errorf("entity must be one of: %s", strings.Join(ListPDFEntities(), ", ")))
	}

	filters := map[string]any{}
	var labels []string
	if raw, ok := args["filters"].(map[string]any); ok {
		allowed := map[string]bool{}
		for _, f := range e.Filters {
			allowed[f] = true
		}
		keys := make([]string, 0, len(raw))
		for k := range raw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := raw[k]
			if !allowed[k] {
				if len(e.Filters) == 0 {
					return errorResult(fmt.Errorf("%s takes no filters", name))
				}
				return errorResult(fmt.Errorf("unknown filter %q for %s; supported: %s", k, name, strings.Join(e.Filters, ", ")))
			}
			if v == nil || str(v) == "" {
				continue
			}
			filters[k] = v
			if k != "sort" && k != "order" {
				labels = append(labels, humanize(k)+": "+str(v))
			}
		}
	}

	max := listPDFDefaultMax
	if l, ok := toFloat(args["max_rows"]); ok && l > 0 {
		max = int(l)
	}
	if max > listPDFHardMax {
		max = listPDFHardMax
	}

	rows, totalRows, err := fetchAllRows(ctx, tc, e, filters, max)
	if err != nil {
		return errorResult(err)
	}
	if e.Sort != nil && filters["sort"] == nil {
		e.Sort(rows)
	}

	columns := e.Columns
	if fields, ok := args["columns"].([]any); ok && len(fields) > 0 {
		names := make([]string, 0, len(fields))
		for _, f := range fields {
			names = append(names, str(f))
		}
		columns = customColumns(e, names, rows)
		if len(columns) == 0 {
			return errorResult(errors.New("columns: give at least one field name"))
		}
	}

	title := e.Title
	if t := strings.TrimSpace(str(args["title"])); t != "" {
		title = t
	}
	landscape := len(columns) > 5
	if o := str(args["orientation"]); o == "portrait" {
		landscape = false
	} else if o == "landscape" {
		landscape = true
	}

	business := ""
	if b, err := tc.api.getObject(ctx, "/api/v1/business", nil); err == nil {
		if inner, ok := b["business"].(map[string]any); ok {
			b = inner
		}
		business = str(b["name"])
	}

	now := time.Now().In(istOrLocal())
	pdfBytes, err := renderListPDF(listPDFInput{
		business: business, title: title, subtitle: strings.Join(labels, "  |  "),
		columns: columns, rows: rows, totalRows: totalRows, landscape: landscape, generatedAt: now,
	})
	if err != nil {
		return errorResult(fmt.Errorf("could not build the PDF: %w", err))
	}
	if limit := s.cfg.MaxDownloadBytes; limit > 0 && len(pdfBytes) > limit {
		return errorResult(fmt.Errorf("The PDF is %.1f MB, over the %d MB limit. Narrow the filters or lower max_rows.", float64(len(pdfBytes))/1048576, limit/1048576))
	}

	fileName := fmt.Sprintf("%s_%s.pdf", name, now.Format("2006-01-02"))
	f := &downloaded{base64: base64.StdEncoding.EncodeToString(pdfBytes), mimeType: "application/pdf", fileName: fileName, bytes: len(pdfBytes), raw: pdfBytes}
	msg := fmt.Sprintf("Exported %d %s to %s (%d KB), attached as an embedded file.", len(rows), strings.ToLower(e.Title), fileName, kb(len(pdfBytes)))
	if totalRows > len(rows) {
		msg += fmt.Sprintf(" Only the first %d of %d records are included; raise max_rows (up to %d) or narrow the filters for the rest.", len(rows), totalRows, listPDFHardMax)
	}
	return s.deliver(tc.api, delivery, "/exports/"+name, fileName, f, msg)
}

func istOrLocal() *time.Location {
	if loc, err := time.LoadLocation("Asia/Kolkata"); err == nil {
		return loc
	}
	return time.Local
}
