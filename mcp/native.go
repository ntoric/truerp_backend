package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

type nativeFn func(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult

// nativeTools are the tools with their own logic (catalog kinds "custom" and
// "native"). Filled by init() in this file and customer.go / staff_chat.go.
var nativeTools = map[string]nativeFn{}

func str(v any) string { return jsString(v) }

// base64File is the JSON shape the older download tools return.
type base64File struct {
	ID           string `json:"id"`
	MimeType     string `json:"mimeType"`
	Base64Length int    `json:"base64Length"`
	Base64Data   string `json:"base64Data"`
}

func base64Download(route string) nativeFn {
	return func(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
		delivery := takeDelivery(args)
		id := str(args["id"])
		p := strings.Replace(route, ":id", url.PathEscape(id), 1)
		f, err := tc.api.download(ctx, http.MethodGet, p, nil, nil)
		if err != nil {
			return errorResult(err)
		}
		if delivery != deliveryEmbed {
			name := f.fileName
			if name == "" {
				name = id
			}
			return s.deliver(tc.api, delivery, p, name, f, fmt.Sprintf("Downloaded %s (%s, %d KB), attached as an embedded file.", name, f.mimeType, kb(f.bytes)))
		}
		return s.asResult(base64File{ID: id, MimeType: f.mimeType, Base64Length: len(f.base64), Base64Data: f.base64})
	}
}

func getWith(route string, keys ...string) nativeFn {
	return func(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
		q := map[string]any{}
		for _, k := range keys {
			q[k] = args[k]
		}
		data, err := tc.api.get(ctx, route, q)
		if err != nil {
			return errorResult(err)
		}
		return s.asResult(data)
	}
}

func init() {
	nativeTools["ping"] = func(ctx context.Context, s *Server, tc *toolContext, _ map[string]any) *toolResult {
		res, err := tc.api.dispatch(ctx, http.MethodGet, "/health", requestOpts{noAuth: true})
		if err != nil {
			return errorResult(err)
		}
		return s.asResult(struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		}{res.status, string(res.body)})
	}
	nativeTools["download_db_backup_record"] = base64Download("/api/v1/developer-settings/db-backup/records/:id/download")
	nativeTools["portal_invoice_pdf"] = base64Download("/api/v1/portal/invoices/:id/pdf")
	nativeTools["portal_statement_pdf"] = base64Download("/api/v1/portal/statements/:id/pdf")
	nativeTools["get_thermal_print_preview"] = getWith("/api/v1/printer/thermal/preview", "invoice_id")
	nativeTools["get_barcode_print_preview"] = getWith("/api/v1/printer/barcode/preview", "product_id", "count")
	nativeTools["get_oauth_server_metadata"] = getWith("/.well-known/oauth-authorization-server")
	nativeTools["search"] = searchTool
	nativeTools["fetch"] = fetchTool
}

// ---------------------------------------------------------------------------
// search / fetch — the two-tool contract ChatGPT uses for deep research and
// company-knowledge connectors. IDs look like "invoice:<uuid>".
// ---------------------------------------------------------------------------

type searchKind struct {
	name, list, key, get string
	url                  func(id string) string
}

var searchKinds = []searchKind{
	{"invoice", "/api/v1/invoices", "invoices", "/api/v1/invoices/", func(id string) string { return "/invoices/view?id=" + id }},
	{"party", "/api/v1/parties", "parties", "/api/v1/parties/", func(id string) string { return "/parties/ledger?party_id=" + id }},
	{"product", "/api/v1/products", "products", "/api/v1/products/", func(id string) string { return "/products/edit/" + id }},
	{"bill", "/api/v1/purchase/bills", "bills", "/api/v1/purchase/bills/", func(id string) string { return "/purchase-invoices/view?id=" + id }},
}

func kindByName(name string) *searchKind {
	for i := range searchKinds {
		if searchKinds[i].name == name {
			return &searchKinds[i]
		}
	}
	return nil
}

func rowsOf(data any, key string) []map[string]any {
	v := decodeAny(data)
	var arr []any
	switch d := v.(type) {
	case []any:
		arr = d
	case map[string]any:
		for _, k := range []string{key, "data", "items", "results"} {
			if a, ok := d[k].([]any); ok {
				arr = a
				break
			}
		}
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// jsNumber mirrors JavaScript's Number() for JSON values.
func jsNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return math.NaN()
		}
		return f
	case float64:
		return x
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	return math.NaN()
}

// inr formats an amount like "₹12,34,567.89" (en-IN grouping).
func inr(v any) string {
	n := jsNumber(v)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return ""
	}
	neg := n < 0
	s := strconv.FormatFloat(math.Abs(n), 'f', 2, 64)
	intPart, frac := s[:len(s)-3], s[len(s)-2:]
	if len(intPart) > 3 {
		head, tail := intPart[:len(intPart)-3], intPart[len(intPart)-3:]
		var groups []string
		for len(head) > 2 {
			groups = append([]string{head[len(head)-2:]}, groups...)
			head = head[:len(head)-2]
		}
		if head != "" {
			groups = append([]string{head}, groups...)
		}
		intPart = strings.Join(groups, ",") + "," + tail
	}
	out := "₹" + intPart + "." + frac
	if neg {
		out = "-" + out
	}
	return out
}

func day(v any) string {
	s := str(v)
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

func truthyJS(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f != 0 && !math.IsNaN(f)
	}
	return true
}

func partyName(r map[string]any) string {
	if p, ok := r["party"].(map[string]any); ok && p["name"] != nil {
		return str(p["name"])
	}
	if r["party_name"] != nil {
		return str(r["party_name"])
	}
	if v, ok := r["vendor"].(map[string]any); ok && v["name"] != nil {
		return str(v["name"])
	}
	return str(r["customer_name"])
}

func joinNonEmpty(parts ...string) string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

func recordTitle(kind string, r map[string]any) string {
	has := func(k string) bool { _, ok := r[k]; return ok }
	switch kind {
	case "invoice":
		return joinNonEmpty("Invoice "+str(r["invoice_number"]), partyName(r), inr(r["total_amount"]), str(r["status"]), day(r["date"]))
	case "bill":
		return joinNonEmpty("Purchase bill "+str(r["bill_number"]), partyName(r), inr(r["total_amount"]), str(r["status"]), day(r["bill_date"]))
	case "party":
		bal := ""
		if has("balance") {
			bal = "balance " + inr(r["balance"])
		}
		return joinNonEmpty(str(r["name"]), str(r["party_type"]), bal, str(r["phone"]))
	case "product":
		code := r["item_code"]
		if !truthyJS(code) {
			code = r["sku"]
		}
		price, stock := "", ""
		if has("sale_price") {
			price = "price " + inr(r["sale_price"])
		}
		if has("stock") {
			stock = "stock " + str(r["stock"])
		}
		return joinNonEmpty(str(r["name"]), str(code), price, stock)
	}
	return ""
}

func (s *Server) recordLink(kind *searchKind, id string) string {
	if s.cfg.AppURL != "" {
		return s.cfg.AppURL + kind.url(id)
	}
	return "truerp://" + kind.name + "/" + id
}

type searchHit struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
}

func searchTool(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
	query := strings.TrimSpace(str(args["query"]))
	var kinds []*searchKind
	if types, ok := args["types"].([]any); ok && len(types) > 0 {
		for _, t := range types {
			if k := kindByName(str(t)); k != nil {
				kinds = append(kinds, k)
			}
		}
	} else {
		for i := range searchKinds {
			kinds = append(kinds, &searchKinds[i])
		}
	}
	limit := 5
	if l, ok := toFloat(args["limit"]); ok {
		limit = int(l)
	}

	hits := make([][]searchHit, len(kinds))
	errs := make([]string, len(kinds))
	var wg sync.WaitGroup
	for i, k := range kinds {
		wg.Add(1)
		go func(i int, k *searchKind) {
			defer wg.Done()
			data, err := tc.api.get(ctx, k.list, map[string]any{"search": query, "page": 1, "per_page": limit})
			if err != nil {
				errs[i] = k.name + ": " + err.Error()
				return
			}
			rows := rowsOf(data, k.key)
			if len(rows) > limit {
				rows = rows[:limit]
			}
			for _, r := range rows {
				if !truthyJS(r["id"]) {
					continue
				}
				id := str(r["id"])
				t := recordTitle(k.name, r)
				hits[i] = append(hits[i], searchHit{ID: k.name + ":" + id, Title: t, URL: s.recordLink(k, id), Text: t})
			}
		}(i, k)
	}
	wg.Wait()

	results := []searchHit{}
	var failed []string
	for i := range kinds {
		results = append(results, hits[i]...)
		if errs[i] != "" {
			failed = append(failed, errs[i])
		}
	}
	if len(results) == 0 && len(failed) == len(kinds) && len(kinds) > 0 {
		return errorResult(errors.New(strings.Join(failed, "; ")))
	}
	if len(failed) > 0 {
		return textResult(marshalPlain(struct {
			Results       []searchHit `json:"results"`
			PartialErrors []string    `json:"partial_errors"`
		}{results, failed}, false))
	}
	return textResult(marshalPlain(struct {
		Results []searchHit `json:"results"`
	}{results}, false))
}

func fetchTool(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
	raw := strings.TrimSpace(str(args["id"]))
	kindName, id := "", raw
	if i := strings.Index(raw, ":"); i > 0 {
		kindName, id = raw[:i], raw[i+1:]
	}
	k := kindByName(kindName)
	if k == nil {
		return errorResult(errors.New("id must look like 'invoice:<uuid>', 'bill:<uuid>', 'party:<uuid>' or 'product:<uuid>' (as returned by search)"))
	}
	data, err := tc.api.get(ctx, k.get+url.PathEscape(id), nil)
	if err != nil {
		return errorResult(err)
	}
	var body any = decodeAny(data)
	if m, ok := body.(map[string]any); ok {
		if inner, ok := m[k.name].(map[string]any); ok {
			body = inner
		}
	}
	text := marshalPlain(body, true)
	if r := []rune(text); len(r) > 50000 {
		text = string(r[:50000]) + "\n…[truncated]"
	}
	title := ""
	if m, ok := body.(map[string]any); ok {
		title = recordTitle(k.name, m)
	}
	if title == "" {
		title = raw
	}
	return textResult(marshalPlain(struct {
		ID       string            `json:"id"`
		Title    string            `json:"title"`
		Text     string            `json:"text"`
		URL      string            `json:"url"`
		Metadata map[string]string `json:"metadata"`
	}{raw, title, text, s.recordLink(k, id), map[string]string{"type": k.name, "record_id": id}}, false))
}

// HasNative reports whether a tool has a Go implementation.
func HasNative(name string) bool { return nativeTools[name] != nil }
