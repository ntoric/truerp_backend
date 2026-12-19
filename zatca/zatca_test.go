package zatca

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var riyadh = time.FixedZone("AST", 3*3600)

func sampleInvoice(simplified bool, icv int64, pih string) Invoice {
	inv := Invoice{
		Number:     "SME" + uuid.NewString()[:8],
		UUID:       uuid.NewString(),
		IssueTime:  time.Now().In(riyadh).Add(-time.Minute),
		TypeCode:   TypeInvoice,
		Simplified: simplified,
		Currency:   "SAR",
		Supplier: Party{Name: "Maximum Speed Tech Supply LTD", VATNumber: "399999999900003", OtherID: "1010010000", OtherIDScheme: "CRN",
			Street: "Prince Sultan", Building: "2322", District: "Al-Murabba", City: "Riyadh", PostalCode: "23333"},
		Customer: Party{Name: "Fatoora Samples LTD"},
		Lines: []Line{
			{Name: "Book", Quantity: 33, NetAmount: 99, Category: CatStandard, Percent: 15},
			{Name: "Pen", Quantity: 3, NetAmount: 102, Category: CatStandard, Percent: 15},
			{Name: "Medicine", Quantity: 1, NetAmount: 50, Category: CatZero, Percent: 0, ExemptionCode: "VATEX-SA-35", ExemptionReason: "Medicines and medical equipment"},
		},
		Charges:          []Charge{{Reason: "Delivery", Amount: 10, Category: CatStandard, Percent: 15}},
		PaymentMeansCode: "10",
		ICV:              icv,
		PIH:              pih,
	}
	if !simplified {
		inv.Customer = Party{Name: "Fatoora Samples LTD", VATNumber: "399999999800003", Street: "Salah Al-Din", Building: "1111",
			District: "Al-Murooj", City: "Riyadh", PostalCode: "12222"}
		inv.SupplyDate = inv.IssueTime.Format("2006-01-02")
	}
	return inv
}

func TestTotalsFollowKSARounding(t *testing.T) {
	tot := ComputeTotals(sampleInvoice(true, 1, InitialPIH))
	// Standard category: 99 + 102 + 10 charge = 211 → 31.65 VAT.
	if tot.LineExtension != 251 || tot.ChargeTotal != 10 || tot.TaxExclusive != 261 || tot.TaxTotal != 31.65 || tot.Payable != 292.65 {
		t.Fatalf("totals: %+v", tot)
	}
	if len(tot.Subtotals) != 2 || tot.Subtotals[1].Category != CatZero || tot.Subtotals[1].Taxable != 50 {
		t.Fatalf("subtotals: %+v", tot.Subtotals)
	}
}

func TestPhase1QR(t *testing.T) {
	qr := QRPhase1("Bobs Records", "310122393500003", time.Date(2022, 4, 25, 15, 30, 0, 0, riyadh), 1000, 150)
	f, err := DecodeQR(qr)
	if err != nil || string(f[1]) != "Bobs Records" || string(f[2]) != "310122393500003" ||
		string(f[3]) != "2022-04-25T15:30:00" || string(f[4]) != "1000.00" || string(f[5]) != "150.00" {
		t.Fatalf("decoded %v (%v)", f, err)
	}
}

// selfSignedCert builds a stand-in CSID so signing can be tested offline.
func selfSignedCert(t *testing.T, key *PrivateKey) *Certificate {
	t.Helper()
	return &Certificate{
		Base64:       base64.StdEncoding.EncodeToString([]byte("test-certificate")),
		IssuerName:   "CN=TSZEINVOICE-SubCA-1, DC=extgazt, DC=gov, DC=local",
		SerialNumber: "379112742831380471835263969587287663520528387",
		PublicKey:    key.PublicKeyDER(),
		Signature:    []byte{0x30, 0x02, 0x01, 0x01},
	}
}

func TestSignProducesVerifiableStampAndChain(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert := selfSignedCert(t, key)
	inv := sampleInvoice(true, 1, InitialPIH)
	s, err := Sign(inv, key, cert, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The hash covers the document without UBLExtensions, QR and Signature.
	body := inv.build(nil, ComputeTotals(inv))
	sum := sha256.Sum256([]byte(body))
	if s.Hash != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatal("hash does not match the canonical body")
	}
	if strings.Contains(body, "UBLExtensions") || strings.Contains(body, ">QR<") || strings.Contains(body, "cac:Signature") {
		t.Fatal("hashed body must exclude the stamp")
	}
	sig, _ := base64.StdEncoding.DecodeString(s.Signature)
	if !VerifySHA256(key.PublicKeyDER(), sum[:], sig) {
		t.Fatal("signature does not verify")
	}
	f, err := DecodeQR(s.QR)
	if err != nil || string(f[6]) != s.Hash || string(f[7]) != s.Signature || string(f[4]) != "292.65" || len(f[9]) == 0 {
		t.Fatalf("QR tags: %v", err)
	}
	if !strings.HasPrefix(s.XML, `<?xml version="1.0" encoding="UTF-8"?>`) || !strings.Contains(s.XML, s.Hash) {
		t.Fatal("signed XML incomplete")
	}
	// Key PEM round-trips.
	k2, err := ParsePrivateKey(key.PEM())
	if err != nil || string(k2.PublicKeyDER()) != string(key.PublicKeyDER()) {
		t.Fatalf("key round-trip: %v", err)
	}
}

func TestCSRIsWellFormed(t *testing.T) {
	key, _ := GenerateKey()
	csr, err := CreateCSR(key, CSRInput{CommonName: "TruERP-1", SerialNumber: "1-TruERP|2-1.0|3-" + uuid.NewString(),
		OrganizationUnit: "Riyadh Branch", OrganizationName: "Maximum Speed Tech", VATNumber: "399999999900003", InvoiceTypes: "1100"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode([]byte(csr))
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		t.Fatal("not a CSR PEM")
	}
	if _, err := CreateCSR(key, CSRInput{CommonName: "x"}); err == nil {
		t.Fatal("incomplete input must be refused")
	}
}

// TestSandboxCompliance runs the real onboarding + compliance checks against
// ZATCA's developer portal with synthetic data. Opt in with ZATCA_SANDBOX=1.
func TestSandboxCompliance(t *testing.T) {
	if os.Getenv("ZATCA_SANDBOX") != "1" {
		t.Skip("set ZATCA_SANDBOX=1 to run against the ZATCA developer portal")
	}
	key, _ := GenerateKey()
	csr, err := CreateCSR(key, CSRInput{CommonName: "TST-886431145-399999999900003", SerialNumber: "1-TST|2-TST|3-ed22f1d8-e6a2-1118-9b58-d9a8f11e445f",
		OrganizationUnit: "Riyadh Branch", OrganizationName: "Maximum Speed Tech Supply LTD", VATNumber: "399999999900003",
		InvoiceTypes: "1100", Location: "RRRD2929", Industry: "Supply activities", Environment: EnvDeveloper})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client := NewClient(EnvDeveloper)
	csid, err := client.ComplianceCSID(ctx, csr, "123345")
	if err != nil {
		t.Fatalf("compliance CSID: %v", err)
	}
	cert, err := ParseBinarySecurityToken(csid.BinarySecurityToken)
	if err != nil {
		t.Fatalf("parse CSID: %v", err)
	}
	t.Logf("certificate issuer %q serial %s", cert.IssuerName, cert.SerialNumber)
	creds := Credentials{Token: csid.BinarySecurityToken, Secret: csid.Secret}

	// Every document type declared in "1100" must pass before ZATCA issues
	// the production CSID: invoice, credit note and debit note, standard and
	// simplified.
	pih := InitialPIH
	icv := int64(0)
	var docs []Invoice
	for _, simplified := range []bool{false, true} {
		inv := sampleInvoice(simplified, 0, "")
		docs = append(docs, inv)
		for _, tc := range []string{TypeCreditNote, TypeDebitNote} {
			n := sampleInvoice(simplified, 0, "")
			n.TypeCode, n.BillingReference, n.InstructionNote = tc, inv.Number, "Price adjustment"
			docs = append(docs, n)
		}
	}
	kind := func(inv Invoice) string {
		return inv.TypeCode + map[bool]string{true: " simplified", false: " standard"}[inv.Simplified]
	}
	submit := func(name string, inv Invoice, send func(Signed) (SubmitResponse, error)) SubmitResponse {
		icv++
		inv.ICV, inv.PIH = icv, pih
		s, err := Sign(inv, key, cert, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		res, err := send(s)
		if err != nil {
			t.Fatalf("%s %s: %v", name, kind(inv), err)
		}
		for _, m := range append(res.ValidationResults.ErrorMessages, res.ValidationResults.WarningMessages...) {
			t.Logf("%s %s [%s] %s: %s", name, kind(inv), m.Type, m.Code, m.Message)
		}
		if len(res.ValidationResults.ErrorMessages) > 0 || res.ValidationResults.Status == "ERROR" {
			t.Errorf("%s %s rejected: status %s (HTTP %d)", name, kind(inv), res.ValidationResults.Status, res.HTTPStatus)
		}
		pih = s.Hash
		return res
	}
	for _, inv := range docs {
		inv := inv
		submit("compliance", inv, func(s Signed) (SubmitResponse, error) {
			return client.ComplianceInvoice(ctx, creds, inv.UUID, s.Hash, s.XML)
		})
	}

	prod, err := client.ProductionCSID(ctx, creds, csid.RequestID.String())
	if err != nil {
		t.Fatalf("production CSID: %v", err)
	}
	prodCert, err := ParseBinarySecurityToken(prod.BinarySecurityToken)
	if err != nil {
		t.Fatalf("parse production CSID: %v", err)
	}
	cert = prodCert
	prodCreds := Credentials{Token: prod.BinarySecurityToken, Secret: prod.Secret}

	simplified := sampleInvoice(true, 0, "")
	res := submit("reporting", simplified, func(s Signed) (SubmitResponse, error) {
		return client.Report(ctx, prodCreds, simplified.UUID, s.Hash, s.XML)
	})
	t.Logf("reporting status %q (HTTP %d)", res.ReportingStatus, res.HTTPStatus)
	standard := sampleInvoice(false, 0, "")
	res = submit("clearance", standard, func(s Signed) (SubmitResponse, error) {
		return client.Clear(ctx, prodCreds, standard.UUID, s.Hash, s.XML)
	})
	t.Logf("clearance status %q (HTTP %d), cleared XML %d bytes", res.ClearanceStatus, res.HTTPStatus, len(res.ClearedInvoice))
	if dir := os.Getenv("ZATCA_DUMP"); dir != "" && res.ClearedInvoice != "" {
		x, _ := base64.StdEncoding.DecodeString(res.ClearedInvoice)
		_ = os.WriteFile(dir+"/cleared.xml", x, 0o644)
	}
}

// TestSignedPropertiesDigestMatchesZATCA pins the SignedProperties layout to
// a real stamp written by ZATCA on a cleared invoice (developer portal): the
// same inputs must give ZATCA's DigestValue. Reporting rejects any other
// layout with "signed-properties-hashing".
func TestSignedPropertiesDigestMatchesZATCA(t *testing.T) {
	got := sha256HexB64(signedProperties(
		"2026-12-19T07:06:08",
		"ZDMwMmI0MTE1NzVjOTU2NTk4YzVlODhhYmI0ODU2NDUyNTU2YTVhYjhhMDFmN2FjYjk1YTA2OWQ0NjY2MjQ4NQ==",
		"CN=PRZEINVOICESCA4-CA, DC=extgazt, DC=gov, DC=local",
		"379112742831380471835263969587287663520528387",
	))
	if want := "Njk5MmU0YzBhZTkxMzhiNjY4YmM2M2ZmZWUwN2I3ZmE2YWRkMTk0YWMyNGQ5NWY5YjdmNzAwY2RlMmM4NzY0YQ=="; got != want {
		t.Fatalf("signed properties digest = %s, want ZATCA's %s", got, want)
	}
}
