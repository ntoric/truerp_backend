package zatca

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// InitialPIH is the "previous invoice hash" of a device's first invoice:
// base64 of the hex SHA-256 of "0".
const InitialPIH = "NWZlY2ViNjZmZmM4NmYzOGQ5NTI3ODZjNmQ2OTZjNzljMmRiYzIzOWRkNGU5MWI0NjcyOWQ3M2EyN2ZiNTdlOQ=="

// Document type codes (UNTDID 1001).
const (
	TypeInvoice    = "388"
	TypeCreditNote = "381"
	TypeDebitNote  = "383"
)

// VAT category codes (UNCL 5305).
const (
	CatStandard   = "S"
	CatZero       = "Z"
	CatExempt     = "E"
	CatOutOfScope = "O"
)

// Party is a seller or buyer.
type Party struct {
	Name          string
	VATNumber     string // 15 digits; empty for unregistered buyers
	OtherID       string // seller: CR number etc.
	OtherIDScheme string // CRN, MOM, MLS, SAG, OTH, 700, NAT, IQA, …
	Street        string
	Building      string // 4 digits
	District      string // CitySubdivisionName
	City          string
	PostalCode    string // 5 digits
	Country       string // ISO alpha-2, default SA
}

// Line is one invoice line. NetAmount is the line's VAT-exclusive value
// after line discounts (2 decimals).
type Line struct {
	Name            string
	Quantity        float64
	UnitCode        string // UN/ECE rec 20; default PCE
	NetAmount       float64
	Category        string // S, Z, E, O
	Percent         float64
	ExemptionCode   string // VATEX-SA-… for Z, E, O
	ExemptionReason string
}

// Charge is a document-level charge (freight, packing…), VAT-exclusive.
type Charge struct {
	Reason   string
	Amount   float64
	Category string
	Percent  float64
}

// Invoice is the data needed to produce a ZATCA UBL invoice, credit or
// debit note.
type Invoice struct {
	Number     string
	UUID       string
	IssueTime  time.Time // in Asia/Riyadh
	TypeCode   string    // 388, 381, 383
	Simplified bool      // B2C (reporting) vs standard B2B (clearance)
	Currency   string    // SAR

	Supplier Party
	Customer Party

	SupplyDate       string // YYYY-MM-DD; required for standard invoices
	PaymentMeansCode string // UNTDID 4461: 10 cash, 30 credit, 42 bank, 48 card, 1 not defined
	// Credit/debit notes: the original invoice number and the reason.
	BillingReference string
	InstructionNote  string

	Lines   []Line
	Charges []Charge
	// Prepaid is value already paid (e.g. redeemed loyalty cashback);
	// Rounding is the payable rounding amount.
	Prepaid  float64
	Rounding float64

	ICV int64  // invoice counter value
	PIH string // previous invoice hash
}

// Subtotal is one VAT breakdown row.
type Subtotal struct {
	Category        string
	Percent         float64
	ExemptionCode   string
	ExemptionReason string
	Taxable         float64
	Tax             float64
}

// Totals are the document totals as ZATCA validates them.
type Totals struct {
	LineExtension float64
	ChargeTotal   float64
	TaxExclusive  float64
	TaxTotal      float64
	TaxInclusive  float64
	Prepaid       float64
	Rounding      float64
	Payable       float64
	Subtotals     []Subtotal
}

func r2(v float64) float64 { return math.Round(v*100) / 100 }

// LineVAT is a line's VAT as ZATCA computes it (BR-KSA-50).
func LineVAT(l Line) float64 { return r2(l.NetAmount * l.Percent / 100) }

// ComputeTotals applies the KSA calculation rules: VAT per category is
// rounded on the category total (BR-S-09), not summed from lines.
func ComputeTotals(inv Invoice) Totals {
	type key struct {
		cat  string
		pct  float64
		code string
	}
	groups := map[key]*Subtotal{}
	var order []key
	add := func(cat string, pct float64, code, reason string, amount float64) {
		k := key{cat, pct, code}
		if groups[k] == nil {
			groups[k] = &Subtotal{Category: cat, Percent: pct, ExemptionCode: code, ExemptionReason: reason}
			order = append(order, k)
		}
		groups[k].Taxable += amount
	}
	var t Totals
	for _, l := range inv.Lines {
		t.LineExtension += r2(l.NetAmount)
		add(l.Category, l.Percent, l.ExemptionCode, l.ExemptionReason, r2(l.NetAmount))
	}
	for _, c := range inv.Charges {
		t.ChargeTotal += r2(c.Amount)
		add(c.Category, c.Percent, "", "", r2(c.Amount))
	}
	for _, k := range order {
		s := groups[k]
		s.Taxable = r2(s.Taxable)
		s.Tax = r2(s.Taxable * s.Percent / 100)
		t.TaxTotal += s.Tax
		t.Subtotals = append(t.Subtotals, *s)
	}
	t.LineExtension = r2(t.LineExtension)
	t.ChargeTotal = r2(t.ChargeTotal)
	t.TaxExclusive = r2(t.LineExtension + t.ChargeTotal)
	t.TaxTotal = r2(t.TaxTotal)
	t.TaxInclusive = r2(t.TaxExclusive + t.TaxTotal)
	t.Prepaid = r2(inv.Prepaid)
	t.Rounding = r2(inv.Rounding)
	t.Payable = r2(t.TaxInclusive - t.Prepaid + t.Rounding)
	return t
}

func (inv *Invoice) validate() error {
	switch {
	case inv.Number == "" || inv.UUID == "":
		return errors.New("number and UUID are required")
	case inv.ICV <= 0:
		return errors.New("invoice counter must be positive")
	case inv.PIH == "":
		return errors.New("previous invoice hash is required")
	case len(inv.Lines) == 0:
		return errors.New("at least one line is required")
	case len(inv.Supplier.VATNumber) != 15:
		return errors.New("seller VAT number must be 15 digits")
	case (inv.TypeCode == TypeCreditNote || inv.TypeCode == TypeDebitNote) && (inv.BillingReference == "" || inv.InstructionNote == ""):
		return errors.New("credit and debit notes need the original invoice number and a reason")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Canonical XML writer. Output is already in C14N form (no self-closing
// tags, sorted attributes, escaped text, no insignificant whitespace), so
// hashing the serialized bytes equals hashing their canonicalization.
// ---------------------------------------------------------------------------

type node struct {
	name     string
	attrs    [][2]string
	text     string
	children []*node
	raw      string // pre-serialized canonical XML (signature block)
}

func el(name string, children ...*node) *node { return &node{name: name, children: children} }
func tx(name, text string) *node              { return &node{name: name, text: text} }
func (n *node) attr(k, v string) *node        { n.attrs = append(n.attrs, [2]string{k, v}); return n }
func (n *node) add(c ...*node) *node {
	for _, x := range c {
		if x != nil {
			n.children = append(n.children, x)
		}
	}
	return n
}

var textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#xD;")
var attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", "\"", "&quot;", "\t", "&#x9;", "\n", "&#xA;", "\r", "&#xD;")

func (n *node) write(b *strings.Builder) {
	if n.raw != "" {
		b.WriteString(n.raw)
		return
	}
	b.WriteByte('<')
	b.WriteString(n.name)
	// C14N: namespace declarations first (default, then by prefix), then
	// attributes by name (all ours are unqualified).
	var ns, plain [][2]string
	for _, a := range n.attrs {
		if a[0] == "xmlns" || strings.HasPrefix(a[0], "xmlns:") {
			ns = append(ns, a)
		} else {
			plain = append(plain, a)
		}
	}
	sort.SliceStable(ns, func(i, j int) bool { return ns[i][0] < ns[j][0] })
	sort.SliceStable(plain, func(i, j int) bool { return plain[i][0] < plain[j][0] })
	for _, a := range append(ns, plain...) {
		b.WriteString(" " + a[0] + `="` + attrEscaper.Replace(a[1]) + `"`)
	}
	b.WriteByte('>')
	b.WriteString(textEscaper.Replace(n.text))
	for _, c := range n.children {
		c.write(b)
	}
	b.WriteString("</" + n.name + ">")
}

func (n *node) String() string {
	var b strings.Builder
	n.write(&b)
	return b.String()
}

// ---------------------------------------------------------------------------
// UBL document
// ---------------------------------------------------------------------------

func amt(v float64) string { return strconv.FormatFloat(r2(v), 'f', 2, 64) }

func qty(v float64) string {
	s := strconv.FormatFloat(v, 'f', 6, 64)
	return s
}

// money is an amount element with the document currency.
func (inv *Invoice) money(name string, v float64) *node {
	return tx(name, amt(v)).attr("currencyID", inv.Currency)
}

func taxCategory(name, cat string, pct float64, code, reason string, withScheme bool) *node {
	id := tx("cbc:ID", cat)
	scheme := tx("cbc:ID", "VAT")
	if withScheme {
		id.attr("schemeAgencyID", "6").attr("schemeID", "UN/ECE 5305")
		scheme.attr("schemeAgencyID", "6").attr("schemeID", "UN/ECE 5153")
	}
	n := el(name, id, tx("cbc:Percent", amt(pct)))
	if cat != CatStandard && code != "" {
		n.add(tx("cbc:TaxExemptionReasonCode", code), tx("cbc:TaxExemptionReason", reason))
	}
	return n.add(el("cac:TaxScheme", scheme))
}

func partyNode(p Party, supplier bool) *node {
	party := el("cac:Party")
	if p.OtherID != "" {
		scheme := p.OtherIDScheme
		if scheme == "" {
			scheme = "CRN"
		}
		party.add(el("cac:PartyIdentification", tx("cbc:ID", p.OtherID).attr("schemeID", scheme)))
	}
	country := p.Country
	if country == "" {
		country = "SA"
	}
	addr := el("cac:PostalAddress")
	if p.Street != "" {
		addr.add(tx("cbc:StreetName", p.Street))
	}
	if p.Building != "" {
		addr.add(tx("cbc:BuildingNumber", p.Building))
	}
	if p.District != "" {
		addr.add(tx("cbc:CitySubdivisionName", p.District))
	}
	if p.City != "" {
		addr.add(tx("cbc:CityName", p.City))
	}
	if p.PostalCode != "" {
		addr.add(tx("cbc:PostalZone", p.PostalCode))
	}
	addr.add(el("cac:Country", tx("cbc:IdentificationCode", country)))
	party.add(addr)
	if p.VATNumber != "" || supplier {
		party.add(el("cac:PartyTaxScheme", tx("cbc:CompanyID", p.VATNumber), el("cac:TaxScheme", tx("cbc:ID", "VAT"))))
	} else {
		party.add(el("cac:PartyTaxScheme", el("cac:TaxScheme", tx("cbc:ID", "VAT"))))
	}
	if p.Name != "" {
		party.add(el("cac:PartyLegalEntity", tx("cbc:RegistrationName", p.Name)))
	}
	return party
}

// rootName is the UBL root element for the document type.
func (inv *Invoice) rootName() string { return "Invoice" }

// build serializes the document. With stamp == nil it produces the hashed
// form (no UBLExtensions, no QR, no cac:Signature).
func (inv *Invoice) build(stamp *stampParts, t Totals) string {
	root := el(inv.rootName()).
		attr("xmlns", "urn:oasis:names:specification:ubl:schema:xsd:Invoice-2").
		attr("xmlns:cac", "urn:oasis:names:specification:ubl:schema:xsd:CommonAggregateComponents-2").
		attr("xmlns:cbc", "urn:oasis:names:specification:ubl:schema:xsd:CommonBasicComponents-2").
		attr("xmlns:ext", "urn:oasis:names:specification:ubl:schema:xsd:CommonExtensionComponents-2")
	if stamp != nil {
		root.add(&node{raw: stamp.extensions})
	}
	subtype := "0100000"
	if inv.Simplified {
		subtype = "0200000"
	}
	root.add(
		tx("cbc:ProfileID", "reporting:1.0"),
		tx("cbc:ID", inv.Number),
		tx("cbc:UUID", inv.UUID),
		tx("cbc:IssueDate", inv.IssueTime.Format("2006-01-02")),
		tx("cbc:IssueTime", inv.IssueTime.Format("15:04:05")),
		tx("cbc:InvoiceTypeCode", inv.TypeCode).attr("name", subtype),
		tx("cbc:DocumentCurrencyCode", inv.Currency),
		tx("cbc:TaxCurrencyCode", inv.Currency),
	)
	if inv.BillingReference != "" {
		root.add(el("cac:BillingReference", el("cac:InvoiceDocumentReference", tx("cbc:ID", inv.BillingReference))))
	}
	root.add(
		el("cac:AdditionalDocumentReference", tx("cbc:ID", "ICV"), tx("cbc:UUID", strconv.FormatInt(inv.ICV, 10))),
		el("cac:AdditionalDocumentReference", tx("cbc:ID", "PIH"),
			el("cac:Attachment", tx("cbc:EmbeddedDocumentBinaryObject", inv.PIH).attr("mimeCode", "text/plain"))),
	)
	if stamp != nil {
		root.add(
			el("cac:AdditionalDocumentReference", tx("cbc:ID", "QR"),
				el("cac:Attachment", tx("cbc:EmbeddedDocumentBinaryObject", stamp.qr).attr("mimeCode", "text/plain"))),
			el("cac:Signature",
				tx("cbc:ID", "urn:oasis:names:specification:ubl:signature:Invoice"),
				tx("cbc:SignatureMethod", "urn:oasis:names:specification:ubl:dsig:enveloped:xades")),
		)
	}
	root.add(
		el("cac:AccountingSupplierParty", partyNode(inv.Supplier, true)),
		el("cac:AccountingCustomerParty", partyNode(inv.Customer, false)),
	)
	if inv.SupplyDate != "" {
		root.add(el("cac:Delivery", tx("cbc:ActualDeliveryDate", inv.SupplyDate)))
	}
	pm := el("cac:PaymentMeans", tx("cbc:PaymentMeansCode", nonEmpty(inv.PaymentMeansCode, "10")))
	if inv.InstructionNote != "" {
		pm.add(tx("cbc:InstructionNote", inv.InstructionNote))
	}
	root.add(pm)
	for _, c := range inv.Charges {
		root.add(el("cac:AllowanceCharge",
			tx("cbc:ChargeIndicator", "true"),
			tx("cbc:AllowanceChargeReasonCode", chargeReasonCode(c.Reason)),
			tx("cbc:AllowanceChargeReason", nonEmpty(c.Reason, "Charge")),
			inv.money("cbc:Amount", c.Amount),
			taxCategory("cac:TaxCategory", c.Category, c.Percent, "", "", true)))
	}
	root.add(el("cac:TaxTotal", inv.money("cbc:TaxAmount", t.TaxTotal)))
	tt := el("cac:TaxTotal", inv.money("cbc:TaxAmount", t.TaxTotal))
	for _, s := range t.Subtotals {
		tt.add(el("cac:TaxSubtotal",
			inv.money("cbc:TaxableAmount", s.Taxable),
			inv.money("cbc:TaxAmount", s.Tax),
			taxCategory("cac:TaxCategory", s.Category, s.Percent, s.ExemptionCode, s.ExemptionReason, true)))
	}
	root.add(tt)
	lmt := el("cac:LegalMonetaryTotal",
		inv.money("cbc:LineExtensionAmount", t.LineExtension),
		inv.money("cbc:TaxExclusiveAmount", t.TaxExclusive),
		inv.money("cbc:TaxInclusiveAmount", t.TaxInclusive),
		inv.money("cbc:AllowanceTotalAmount", 0))
	if t.ChargeTotal != 0 {
		lmt.add(inv.money("cbc:ChargeTotalAmount", t.ChargeTotal))
	}
	lmt.add(inv.money("cbc:PrepaidAmount", t.Prepaid))
	if t.Rounding != 0 {
		lmt.add(inv.money("cbc:PayableRoundingAmount", t.Rounding))
	}
	lmt.add(inv.money("cbc:PayableAmount", t.Payable))
	root.add(lmt)

	for i, l := range inv.Lines {
		vat := LineVAT(l)
		q := l.Quantity
		if q <= 0 {
			q = 1
		}
		root.add(el("cac:InvoiceLine",
			tx("cbc:ID", strconv.Itoa(i+1)),
			tx("cbc:InvoicedQuantity", qty(q)).attr("unitCode", nonEmpty(l.UnitCode, "PCE")),
			inv.money("cbc:LineExtensionAmount", l.NetAmount),
			el("cac:TaxTotal", inv.money("cbc:TaxAmount", vat), inv.money("cbc:RoundingAmount", r2(l.NetAmount)+vat)),
			el("cac:Item",
				tx("cbc:Name", nonEmpty(l.Name, "Item")),
				taxCategory("cac:ClassifiedTaxCategory", l.Category, l.Percent, "", "", false)),
			el("cac:Price", tx("cbc:PriceAmount", unitPrice(l.NetAmount, q)).attr("currencyID", inv.Currency)),
		))
	}
	return root.String()
}

// chargeReasonCode maps a charge label to UNTDID 7161 (BR-KSA-19):
// FC freight for delivery/shipping, otherwise ZZZ (mutually defined).
func chargeReasonCode(reason string) string {
	r := strings.ToLower(reason)
	for _, w := range []string{"freight", "delivery", "shipping", "transport", "courier"} {
		if strings.Contains(r, w) {
			return "FC"
		}
	}
	return "ZZZ"
}

// unitPrice is the net unit price such that round2(qty × price) equals the
// line amount.
func unitPrice(net, q float64) string {
	for d := 2; d <= 10; d++ {
		p, _ := strconv.ParseFloat(strconv.FormatFloat(net/q, 'f', d, 64), 64)
		if r2(p*q) == r2(net) {
			return strconv.FormatFloat(p, 'f', d, 64)
		}
	}
	return strconv.FormatFloat(net/q, 'f', 10, 64)
}

// ---------------------------------------------------------------------------
// QR (TLV, base64)
// ---------------------------------------------------------------------------

// tlv encodes one field. ZATCA lengths are a single byte, so values are
// capped at 255 bytes (cut on a UTF-8 boundary).
func tlv(tag byte, value []byte) []byte {
	if len(value) > 255 {
		value = value[:255]
		for len(value) > 0 && !utf8.Valid(value) {
			value = value[:len(value)-1]
		}
	}
	return append([]byte{tag, byte(len(value))}, value...)
}

// QRPhase1 is the simplified QR (tags 1–5) printed when the business is not
// yet onboarded for Phase 2.
func QRPhase1(seller, vatNumber string, ts time.Time, total, vat float64) string {
	var b []byte
	b = append(b, tlv(1, []byte(seller))...)
	b = append(b, tlv(2, []byte(vatNumber))...)
	b = append(b, tlv(3, []byte(ts.Format("2006-01-02T15:04:05")))...)
	b = append(b, tlv(4, []byte(amt(total)))...)
	b = append(b, tlv(5, []byte(amt(vat)))...)
	return base64.StdEncoding.EncodeToString(b)
}

// DecodeQR returns the TLV fields of a ZATCA QR (for tests and display).
func DecodeQR(s string) (map[int][]byte, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	out := map[int][]byte{}
	for i := 0; i < len(b); {
		if i+2 > len(b) {
			return nil, errors.New("zatca: truncated QR")
		}
		tag, n := int(b[i]), int(b[i+1])
		i += 2
		if i+n > len(b) {
			return nil, errors.New("zatca: truncated QR value")
		}
		out[tag] = b[i : i+n]
		i += n
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Cryptographic stamp
// ---------------------------------------------------------------------------

type stampParts struct {
	extensions string
	qr         string
}

// Signed is a stamped document.
type Signed struct {
	XML       string // full signed UBL with XML declaration
	Hash      string // invoice hash (next PIH)
	Signature string
	QR        string
	Totals    Totals
}

func sha256B64(b []byte) string {
	s := sha256.Sum256(b)
	return base64.StdEncoding.EncodeToString(s[:])
}

func sha256HexB64(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString([]byte(hex.EncodeToString(h[:])))
}

const (
	nsDS    = "http://www.w3.org/2000/09/xmldsig#"
	nsXades = "http://uri.etsi.org/01903/v1.3.2#"
)

// signedProperties is the text the XAdES SignedProperties digest is
// computed over: the element in ZATCA's own layout (indentation, xmlns:ds on
// each ds element, self-closing DigestMethod). This was confirmed against
// the digest ZATCA itself writes when it stamps a cleared invoice; the same
// layout is embedded in the document (signedPropertiesInDocument).
func signedProperties(signingTime, certHash, issuer, serial string) string {
	ds := ` xmlns:ds="` + nsDS + `"`
	in := func(n int) string { return "\n" + strings.Repeat(" ", n) }
	return `<xades:SignedProperties xmlns:xades="` + nsXades + `" Id="xadesSignedProperties">` +
		in(36) + `<xades:SignedSignatureProperties>` +
		in(40) + `<xades:SigningTime>` + signingTime + `</xades:SigningTime>` +
		in(40) + `<xades:SigningCertificate>` +
		in(44) + `<xades:Cert>` +
		in(48) + `<xades:CertDigest>` +
		in(52) + `<ds:DigestMethod` + ds + ` Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"/>` +
		in(52) + `<ds:DigestValue` + ds + `>` + certHash + `</ds:DigestValue>` +
		in(48) + `</xades:CertDigest>` +
		in(48) + `<xades:IssuerSerial>` +
		in(52) + `<ds:X509IssuerName` + ds + `>` + textEscaper.Replace(issuer) + `</ds:X509IssuerName>` +
		in(52) + `<ds:X509SerialNumber` + ds + `>` + serial + `</ds:X509SerialNumber>` +
		in(48) + `</xades:IssuerSerial>` +
		in(44) + `</xades:Cert>` +
		in(40) + `</xades:SigningCertificate>` +
		in(36) + `</xades:SignedSignatureProperties>` +
		in(32) + `</xades:SignedProperties>`
}

// Sign stamps the invoice with the device key and CSID certificate.
func Sign(inv Invoice, key *PrivateKey, cert *Certificate, signingTime time.Time) (Signed, error) {
	if inv.Currency == "" {
		inv.Currency = "SAR"
	}
	if inv.TypeCode == "" {
		inv.TypeCode = TypeInvoice
	}
	if err := inv.validate(); err != nil {
		return Signed{}, fmt.Errorf("zatca: %w", err)
	}
	if key == nil || cert == nil {
		return Signed{}, errors.New("zatca: device key and certificate are required")
	}
	t := ComputeTotals(inv)

	body := inv.build(nil, t)
	digest := sha256.Sum256([]byte(body))
	hash := base64.StdEncoding.EncodeToString(digest[:])
	sig := base64.StdEncoding.EncodeToString(key.SignSHA256(digest[:]))

	certHash := sha256HexB64(cert.Base64)
	st := signingTime.UTC().Format("2006-01-02T15:04:05")
	sp := signedProperties(st, certHash, cert.IssuerName, cert.SerialNumber)
	spHash := sha256HexB64(sp)

	var qr []byte
	qr = append(qr, tlv(1, []byte(inv.Supplier.Name))...)
	qr = append(qr, tlv(2, []byte(inv.Supplier.VATNumber))...)
	qr = append(qr, tlv(3, []byte(inv.IssueTime.Format("2006-01-02T15:04:05")))...)
	qr = append(qr, tlv(4, []byte(amt(t.TaxInclusive)))...)
	qr = append(qr, tlv(5, []byte(amt(t.TaxTotal)))...)
	qr = append(qr, tlv(6, []byte(hash))...)
	qr = append(qr, tlv(7, []byte(sig))...)
	qr = append(qr, tlv(8, cert.PublicKey)...)
	if inv.Simplified {
		qr = append(qr, tlv(9, cert.Signature)...)
	}
	qrB64 := base64.StdEncoding.EncodeToString(qr)

	ext := `<ext:UBLExtensions><ext:UBLExtension><ext:ExtensionURI>urn:oasis:names:specification:ubl:dsig:enveloped:xades</ext:ExtensionURI><ext:ExtensionContent>` +
		`<sig:UBLDocumentSignatures xmlns:sac="urn:oasis:names:specification:ubl:schema:xsd:SignatureAggregateComponents-2" xmlns:sbc="urn:oasis:names:specification:ubl:schema:xsd:SignatureBasicComponents-2" xmlns:sig="urn:oasis:names:specification:ubl:schema:xsd:CommonSignatureComponents-2">` +
		`<sac:SignatureInformation><cbc:ID>urn:oasis:names:specification:ubl:signature:1</cbc:ID>` +
		`<sbc:ReferencedSignatureID>urn:oasis:names:specification:ubl:signature:Invoice</sbc:ReferencedSignatureID>` +
		`<ds:Signature xmlns:ds="` + nsDS + `" Id="signature"><ds:SignedInfo>` +
		`<ds:CanonicalizationMethod Algorithm="http://www.w3.org/2006/12/xml-c14n11"></ds:CanonicalizationMethod>` +
		`<ds:SignatureMethod Algorithm="http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha256"></ds:SignatureMethod>` +
		`<ds:Reference Id="invoiceSignedData" URI=""><ds:Transforms>` +
		`<ds:Transform Algorithm="http://www.w3.org/TR/1999/REC-xpath-19991116"><ds:XPath>not(//ancestor-or-self::ext:UBLExtensions)</ds:XPath></ds:Transform>` +
		`<ds:Transform Algorithm="http://www.w3.org/TR/1999/REC-xpath-19991116"><ds:XPath>not(//ancestor-or-self::cac:Signature)</ds:XPath></ds:Transform>` +
		`<ds:Transform Algorithm="http://www.w3.org/TR/1999/REC-xpath-19991116"><ds:XPath>not(//ancestor-or-self::cac:AdditionalDocumentReference[cbc:ID='QR'])</ds:XPath></ds:Transform>` +
		`<ds:Transform Algorithm="http://www.w3.org/2006/12/xml-c14n11"></ds:Transform>` +
		`</ds:Transforms><ds:DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"></ds:DigestMethod>` +
		`<ds:DigestValue>` + hash + `</ds:DigestValue></ds:Reference>` +
		`<ds:Reference Type="http://www.w3.org/2000/09/xmldsig#SignatureProperties" URI="#xadesSignedProperties">` +
		`<ds:DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha256"></ds:DigestMethod>` +
		`<ds:DigestValue>` + spHash + `</ds:DigestValue></ds:Reference></ds:SignedInfo>` +
		`<ds:SignatureValue>` + sig + `</ds:SignatureValue>` +
		`<ds:KeyInfo><ds:X509Data><ds:X509Certificate>` + cert.Base64 + `</ds:X509Certificate></ds:X509Data></ds:KeyInfo>` +
		`<ds:Object><xades:QualifyingProperties xmlns:xades="` + nsXades + `" Target="signature">` +
		signedPropertiesInDocument(st, certHash, cert.IssuerName, cert.SerialNumber) +
		`</xades:QualifyingProperties></ds:Object></ds:Signature></sac:SignatureInformation></sig:UBLDocumentSignatures>` +
		`</ext:ExtensionContent></ext:UBLExtension></ext:UBLExtensions>`

	full := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + inv.build(&stampParts{extensions: ext, qr: qrB64}, t)
	return Signed{XML: full, Hash: hash, Signature: sig, QR: qrB64, Totals: t}, nil
}

// signedPropertiesInDocument is SignedProperties as embedded in the
// document: the same layout as signedProperties, with the ds and xades
// namespaces inherited from its ancestors instead of redeclared.
func signedPropertiesInDocument(signingTime, certHash, issuer, serial string) string {
	sp := signedProperties(signingTime, certHash, issuer, serial)
	sp = strings.Replace(sp, ` xmlns:xades="`+nsXades+`"`, "", 1)
	return strings.ReplaceAll(sp, ` xmlns:ds="`+nsDS+`"`, "")
}
