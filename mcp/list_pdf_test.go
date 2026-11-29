package mcp_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"truerp/mcp"
)

var linkRe = regexp.MustCompile(`https?://[^\s"]+/mcp/files/[0-9a-f]{64}/[^\s"{]+`)

func pdfBlob(t *testing.T, r callResult) []byte {
	t.Helper()
	for _, c := range r.Content {
		if c.Resource != nil {
			if c.Resource.MimeType != "application/pdf" {
				t.Fatalf("mime %q, want application/pdf", c.Resource.MimeType)
			}
			b, err := base64.StdEncoding.DecodeString(c.Resource.Blob)
			if err != nil {
				t.Fatalf("blob: %v", err)
			}
			return b
		}
	}
	return nil
}

func get(f fixture, rawURL string) *httptest.ResponseRecorder {
	u, _ := url.Parse(rawURL)
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, u.RequestURI(), nil))
	return w
}

func TestExportListPDF(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "", tok)

	if r := f.call(t, tok, sid, "create_categories", `{"categories":[{"name":"Electronics"},{"name":"Mobiles","parent_name":"Electronics"}]}`); r.IsError {
		t.Fatalf("seed categories: %s", text(r))
	}
	for _, p := range []string{`{"name":"Phone ₹ Pro","sale_price":15000,"category":"Mobiles"}`, `{"name":"Cable","sale_price":199.5,"category":"Electronics"}`} {
		if r := f.call(t, tok, sid, "create_product", p); r.IsError {
			t.Fatalf("seed product: %s", text(r))
		}
	}

	// Default delivery: embedded PDF, no link.
	r := f.call(t, tok, sid, "export_list_pdf", `{"entity":"categories"}`)
	if r.IsError {
		t.Fatalf("export categories: %s", text(r))
	}
	if b := pdfBlob(t, r); !strings.HasPrefix(string(b), "%PDF") {
		t.Fatalf("not a PDF: %q", string(b[:min(len(b), 20)]))
	}
	if linkRe.MatchString(text(r)) || !strings.Contains(text(r), "product categories") {
		t.Fatalf("embed result text: %s", text(r))
	}

	// delivery=url: link only, served without auth, then the filters/columns path.
	r = f.call(t, tok, sid, "export_list_pdf", `{"entity":"products","filters":{"search":"cable"},"columns":["name","sale_price","category"],"delivery":"url"}`)
	if r.IsError {
		t.Fatalf("export products: %s", text(r))
	}
	if pdfBlob(t, r) != nil {
		t.Fatal("delivery=url still embedded the file")
	}
	link := linkRe.FindString(text(r))
	if link == "" || !strings.Contains(text(r), "Exported 1 ") {
		t.Fatalf("no link / wrong count: %s", text(r))
	}
	var meta struct {
		URL       string `json:"download_url"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(r.Content[len(r.Content)-1].Text), &meta); err != nil || meta.URL != link || meta.ExpiresAt == "" {
		t.Fatalf("link metadata: %v %+v", err, meta)
	}
	w := get(f, link)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(w.Body.String(), "%PDF") {
		t.Fatalf("GET link: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w := get(f, strings.Replace(link, "/files/", "/files/0", 1)[:len(link)]); w.Code != 404 {
		t.Fatalf("tampered link: %d, want 404", w.Code)
	}

	// delivery=both: file and link.
	r = f.call(t, tok, sid, "export_list_pdf", `{"entity":"parties","delivery":"both"}`)
	if r.IsError || pdfBlob(t, r) == nil || !linkRe.MatchString(text(r)) {
		t.Fatalf("both: %s", text(r))
	}

	// Unknown filters are rejected with the valid ones.
	r = f.call(t, tok, sid, "export_list_pdf", `{"entity":"products","filters":{"colour":"red"}}`)
	if !r.IsError || !strings.Contains(text(r), "search, category, unit") {
		t.Fatalf("bad filter: %s", text(r))
	}

	// Declarative download tools take delivery too.
	cat, _ := mcp.LoadCatalog()
	for _, name := range []string{"export_parties_pdf", "get_invoice_pdf", "get_my_plan_invoice_pdf", "export_list_pdf", "my_invoice_pdf"} {
		tl := cat.Lookup(name)
		if tl == nil || !strings.Contains(string(tl.InputSchema), `"delivery"`) {
			t.Errorf("%s has no delivery argument", name)
		}
	}
	r = f.call(t, tok, sid, "export_parties_pdf", `{"delivery":"url"}`)
	if r.IsError || pdfBlob(t, r) != nil {
		t.Fatalf("export_parties_pdf url: %s", text(r))
	}
	if w := get(f, linkRe.FindString(text(r))); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "%PDF") {
		t.Fatalf("parties link: %d", w.Code)
	}
}

func TestExportListPDFEntitiesAreListable(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read")
	sid := f.open(t, "", tok)
	for _, e := range mcp.ListPDFEntities() {
		r := f.call(t, tok, sid, "export_list_pdf", `{"entity":"`+e+`"}`)
		if r.IsError || pdfBlob(t, r) == nil {
			t.Errorf("%s: %s", e, text(r))
		}
	}
}
