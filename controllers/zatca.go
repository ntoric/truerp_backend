package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"
	"truerp/zatca"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// ZATCA (FATOORA) e-invoicing for Saudi VAT businesses.
//
// Phase 1: every Saudi tax invoice prints a TLV QR code.
// Phase 2 (once the business onboards its e-invoicing unit): each invoice
// and credit note is converted to UBL XML, stamped (hash chain + ECDSA
// signature) and submitted — simplified (B2C) documents are reported,
// standard (B2B, buyer has a VAT number) documents are cleared. Failed
// submissions are retried by a background worker.
// ---------------------------------------------------------------------------

var riyadhTZ = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Riyadh"); err == nil {
		return loc
	}
	return time.FixedZone("AST", 3*3600)
}()

// Document statuses.
const (
	zatcaPending  = "pending"
	zatcaReported = "reported"
	zatcaCleared  = "cleared"
	zatcaRejected = "rejected"
	zatcaFailed   = "failed"
)

const zatcaMaxAttempts = 20

// zatcaLocks serializes the hash chain per business.
var zatcaLocks sync.Map

func zatcaLock(userID uuid.UUID) *sync.Mutex {
	m, _ := zatcaLocks.LoadOrStore(userID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// newZatcaClient is swapped in tests.
var newZatcaClient = func(env zatca.Environment) *zatca.Client { return zatca.NewClient(env) }

func loadZatcaSettings(userID uuid.UUID) (models.ZatcaSettings, bool) {
	var s models.ZatcaSettings
	if err := utils.DB.Where("user_id = ?", userID).First(&s).Error; err != nil {
		return models.ZatcaSettings{UserID: userID, Environment: string(zatca.EnvDeveloper), IDScheme: "CRN",
			InvoiceTypes: "1100", ZeroRatedCode: "VATEX-SA-35", ExportCode: "VATEX-SA-32", ExemptCode: "VATEX-SA-29",
			Status: "not_onboarded"}, false
	}
	return s, true
}

// isSaudiVAT reports a business billing under Saudi VAT.
func isSaudiVAT(t models.TaxSettings) bool {
	return tax.ParseRegime(t.Regime) == tax.RegimeVAT && strings.EqualFold(t.Country, "SA")
}

// zatcaPhase2 reports whether documents are signed and submitted.
func zatcaPhase2(userID uuid.UUID) (models.TaxSettings, models.ZatcaSettings, bool) {
	t := loadTaxSettings(userID)
	if !isSaudiVAT(t) {
		return t, models.ZatcaSettings{}, false
	}
	z, ok := loadZatcaSettings(userID)
	return t, z, ok && z.Enabled && z.Status == "onboarded"
}

// ---------------------------------------------------------------------------
// Mapping TruERP documents to ZATCA documents
// ---------------------------------------------------------------------------

var vatexReasons = map[string]string{
	"VATEX-SA-29":    "Financial services mentioned in Article 29 of the VAT Regulations",
	"VATEX-SA-29-7":  "Life insurance services mentioned in Article 29 of the VAT Regulations",
	"VATEX-SA-30":    "Real estate transactions mentioned in Article 30 of the VAT Regulations",
	"VATEX-SA-32":    "Export of goods",
	"VATEX-SA-33":    "Export of services",
	"VATEX-SA-34-1":  "The international transport of Goods",
	"VATEX-SA-34-2":  "International transport of passengers",
	"VATEX-SA-34-3":  "Services directly connected and incidental to a Supply of international passenger transport",
	"VATEX-SA-34-4":  "Supply of a qualifying means of transport",
	"VATEX-SA-34-5":  "Any services relating to Goods or passenger transportation, as defined in article twenty five of these Regulations",
	"VATEX-SA-35":    "Medicines and medical equipment",
	"VATEX-SA-36":    "Qualifying metals",
	"VATEX-SA-EDU":   "Private education to citizen",
	"VATEX-SA-HEA":   "Private healthcare to citizen",
	"VATEX-SA-MLTRY": "Supply of qualified military goods",
	"VATEX-SA-OOS":   "Not subject to VAT",
}

func zatcaLineCategory(cat string, rate float64, z models.ZatcaSettings) (string, float64, string, string) {
	code := ""
	switch tax.NormalizeCategory(cat) {
	case tax.CategoryZeroRated:
		code = nonEmptyString(z.ZeroRatedCode, "VATEX-SA-35")
		return zatca.CatZero, 0, code, vatexReasons[code]
	case tax.CategoryExport:
		code = nonEmptyString(z.ExportCode, "VATEX-SA-32")
		return zatca.CatZero, 0, code, vatexReasons[code]
	case tax.CategoryExempt:
		code = nonEmptyString(z.ExemptCode, "VATEX-SA-29")
		return zatca.CatExempt, 0, code, vatexReasons[code]
	case tax.CategoryOutOfScope:
		return zatca.CatOutOfScope, 0, "VATEX-SA-OOS", vatexReasons["VATEX-SA-OOS"]
	}
	return zatca.CatStandard, rate, "", ""
}

func nonEmptyString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func zatcaPaymentMeans(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "cash":
		return "10"
	case "card", "credit_card", "debit_card", "upi", "wallet":
		return "48"
	case "bank", "bank_transfer", "neft", "rtgs", "imps", "cheque":
		return "42"
	case "credit", "unpaid":
		return "30"
	}
	return "1"
}

func zatcaSupplier(t models.TaxSettings, z models.ZatcaSettings) zatca.Party {
	return zatca.Party{
		Name: z.SellerName, VATNumber: t.VATNumber, OtherID: z.IDNumber, OtherIDScheme: z.IDScheme,
		Street: z.Street, Building: z.BuildingNumber, District: z.District, City: z.City, PostalCode: z.PostalCode, Country: "SA",
	}
}

func zatcaCustomer(p models.Party) zatca.Party {
	return zatca.Party{
		Name: strings.TrimSpace(p.Name), VATNumber: strings.TrimSpace(p.TRN),
		Street: strings.TrimSpace(p.Address), Building: strings.TrimSpace(p.BuildingNumber), District: strings.TrimSpace(p.District),
		City: strings.TrimSpace(p.City), PostalCode: strings.TrimSpace(p.Pincode), Country: "SA",
	}
}

// zatcaIssueTime keeps the document date and stamps the current Riyadh time.
func zatcaIssueTime(date time.Time) time.Time {
	now := time.Now().In(riyadhTZ)
	d := date.In(riyadhTZ)
	if d.After(now) {
		d = now
	}
	return time.Date(d.Year(), d.Month(), d.Day(), now.Hour(), now.Minute(), now.Second(), 0, riyadhTZ)
}

// zatcaInvoiceFrom maps a saved invoice (with Items and Party loaded).
func zatcaInvoiceFrom(inv models.Invoice, t models.TaxSettings, z models.ZatcaSettings) zatca.Invoice {
	customer := zatcaCustomer(inv.Party)
	out := zatca.Invoice{
		Number: inv.InvoiceNumber, UUID: uuid.NewString(), IssueTime: zatcaIssueTime(inv.Date),
		TypeCode: zatca.TypeInvoice, Simplified: customer.VATNumber == "", Currency: nonEmptyString(inv.Currency, "SAR"),
		Supplier: zatcaSupplier(t, z), Customer: customer,
		PaymentMeansCode: zatcaPaymentMeans(inv.PaymentMode),
		Prepaid:          inv.LoyaltyDiscount, Rounding: inv.RoundOff,
	}
	if !out.Simplified {
		out.SupplyDate = out.IssueTime.Format("2006-01-02")
	}
	for _, it := range inv.Items {
		cat, pct, code, reason := zatcaLineCategory(it.TaxCategory, it.TaxRate, z)
		out.Lines = append(out.Lines, zatca.Line{
			Name: it.Description, Quantity: it.Quantity, NetAmount: itemTaxableValue(it),
			Category: cat, Percent: pct, ExemptionCode: code, ExemptionReason: reason,
		})
	}
	rate := tax.StandardVATRate(tax.Context{Country: t.Country, DefaultVATRate: t.VATRate})
	for _, ch := range additionalChargeRows(inv.AdditionalChargeItems, inv.AdditionalCharges) {
		out.Charges = append(out.Charges, zatca.Charge{Reason: ch.Label, Amount: ch.Amount, Category: zatca.CatStandard, Percent: rate})
	}
	return out
}

// zatcaCreditNoteFrom maps a processed sales return to a credit note.
func zatcaCreditNoteFrom(ret models.SalesReturn, inv models.Invoice, t models.TaxSettings, z models.ZatcaSettings) zatca.Invoice {
	customer := zatcaCustomer(inv.Party)
	out := zatca.Invoice{
		Number: ret.ReturnNumber, UUID: uuid.NewString(), IssueTime: zatcaIssueTime(ret.Date),
		TypeCode: zatca.TypeCreditNote, Simplified: customer.VATNumber == "", Currency: nonEmptyString(inv.Currency, "SAR"),
		Supplier: zatcaSupplier(t, z), Customer: customer,
		BillingReference: inv.InvoiceNumber,
		InstructionNote:  nonEmptyString(strings.TrimSpace(ret.Reason), "Goods returned"),
		PaymentMeansCode: zatcaPaymentMeans(ret.RefundMode),
	}
	if !out.Simplified {
		out.SupplyDate = out.IssueTime.Format("2006-01-02")
	}
	for _, it := range ret.Items {
		cat := tax.CategoryStandard
		if it.TaxRate == 0 {
			cat = tax.CategoryZeroRated
		}
		for _, orig := range inv.Items {
			if orig.ID == it.InvoiceItemID {
				cat = orig.TaxCategory
			}
		}
		c, pct, code, reason := zatcaLineCategory(cat, it.TaxRate, z)
		out.Lines = append(out.Lines, zatca.Line{
			Name: it.Description, Quantity: it.Quantity, NetAmount: it.Quantity * it.UnitPrice,
			Category: c, Percent: pct, ExemptionCode: code, ExemptionReason: reason,
		})
	}
	return out
}

// ---------------------------------------------------------------------------
// Issuing (sign + chain) and submitting
// ---------------------------------------------------------------------------

func zatcaDeviceKey(z models.ZatcaSettings) (*zatca.PrivateKey, *zatca.Certificate, zatca.Credentials, error) {
	keyPEM, err := utils.Decrypt(z.PrivateKeyEnc)
	if err != nil {
		return nil, nil, zatca.Credentials{}, fmt.Errorf("decrypt device key: %w", err)
	}
	key, err := zatca.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, nil, zatca.Credentials{}, err
	}
	cert, err := zatca.ParseBinarySecurityToken(z.ProductionToken)
	if err != nil {
		return nil, nil, zatca.Credentials{}, err
	}
	secret, err := utils.Decrypt(z.ProductionSecretEnc)
	if err != nil {
		return nil, nil, zatca.Credentials{}, fmt.Errorf("decrypt CSID secret: %w", err)
	}
	return key, cert, zatca.Credentials{Token: z.ProductionToken, Secret: secret}, nil
}

// issueZatcaDocument stamps a document as the next link of the business's
// hash chain and stores it. expectTotal (when > 0) guards against a
// document whose ZATCA totals would differ from what TruERP saved.
func issueZatcaDocument(userID uuid.UUID, doc zatca.Invoice, link models.ZatcaDocument, expectTotal float64) (*models.ZatcaDocument, error) {
	mu := zatcaLock(userID)
	mu.Lock()
	defer mu.Unlock()

	_, z, active := zatcaPhase2(userID)
	if !active {
		return nil, nil
	}
	key, cert, _, err := zatcaDeviceKey(z)
	if err != nil {
		return nil, err
	}
	doc.ICV = z.ICV + 1
	doc.PIH = nonEmptyString(z.PIH, zatca.InitialPIH)
	signed, err := zatca.Sign(doc, key, cert, time.Now())
	if err != nil {
		return nil, err
	}
	rec := link
	rec.ID, rec.UserID = uuid.New(), userID
	rec.Number, rec.DocType, rec.Simplified = doc.Number, doc.TypeCode, doc.Simplified
	rec.UUID, rec.ICV, rec.PIH, rec.Hash = doc.UUID, doc.ICV, doc.PIH, signed.Hash
	rec.XML, rec.QR = signed.XML, signed.QR
	rec.Total, rec.VAT = signed.Totals.Payable, signed.Totals.TaxTotal
	rec.Status = zatcaPending
	if expectTotal > 0 && abs(signed.Totals.Payable-expectTotal) > 0.011 {
		rec.LastError = fmt.Sprintf("ZATCA total %.2f differs from the invoice total %.2f", signed.Totals.Payable, expectTotal)
	}
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		return tx.Model(&models.ZatcaSettings{}).Where("id = ?", z.ID).
			Updates(map[string]interface{}{"icv": doc.ICV, "pih": signed.Hash}).Error
	})
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// submitZatcaDocument reports or clears a stored document.
func submitZatcaDocument(docID uuid.UUID) error {
	var doc models.ZatcaDocument
	if err := utils.DB.First(&doc, "id = ?", docID).Error; err != nil {
		return err
	}
	if doc.Status == zatcaReported || doc.Status == zatcaCleared || doc.Status == zatcaRejected {
		return nil
	}
	z, ok := loadZatcaSettings(doc.UserID)
	if !ok || z.Status != "onboarded" {
		return errors.New("ZATCA unit is not onboarded")
	}
	_, _, creds, err := zatcaDeviceKey(z)
	if err != nil {
		return err
	}
	client := newZatcaClient(zatca.ParseEnvironment(z.Environment))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var res zatca.SubmitResponse
	if doc.Simplified {
		res, err = client.Report(ctx, creds, doc.UUID, doc.Hash, doc.XML)
	} else {
		res, err = client.Clear(ctx, creds, doc.UUID, doc.Hash, doc.XML)
	}
	now := time.Now()
	updates := map[string]interface{}{"attempts": doc.Attempts + 1, "submitted_at": &now}
	if err != nil {
		updates["status"], updates["last_error"] = zatcaFailed, err.Error()
		utils.DB.Model(&doc).Updates(updates)
		return err
	}
	msgs, _ := json.Marshal(append(res.ValidationResults.ErrorMessages, res.ValidationResults.WarningMessages...))
	updates["messages"] = string(msgs)
	updates["last_error"] = ""
	switch {
	case res.ReportingStatus == "REPORTED":
		updates["status"] = zatcaReported
	case res.ClearanceStatus == "CLEARED":
		updates["status"] = zatcaCleared
		if xml, err := base64.StdEncoding.DecodeString(res.ClearedInvoice); err == nil && len(xml) > 0 {
			updates["cleared_xml"] = string(xml)
			if qr := extractQR(string(xml)); qr != "" {
				updates["qr"] = qr // ZATCA's own QR replaces ours on cleared invoices
			}
		}
	default:
		updates["status"] = zatcaRejected
		updates["last_error"] = zatcaFirstError(res)
	}
	return utils.DB.Model(&doc).Updates(updates).Error
}

func zatcaFirstError(res zatca.SubmitResponse) string {
	for _, m := range res.ValidationResults.ErrorMessages {
		return m.Code + ": " + m.Message
	}
	return fmt.Sprintf("Rejected by ZATCA (HTTP %d)", res.HTTPStatus)
}

var qrRe = regexp.MustCompile(`<cbc:ID>QR</cbc:ID>\s*<cac:Attachment>\s*<cbc:EmbeddedDocumentBinaryObject[^>]*>([^<]+)<`)

func extractQR(xml string) string {
	if m := qrRe.FindStringSubmatch(xml); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// queueZatcaForInvoice issues the e-invoice for a new invoice and submits it
// in the background. Errors are recorded on the document, never surfaced to
// the sale.
func queueZatcaForInvoice(userID, invoiceID uuid.UUID) {
	t, z, active := zatcaPhase2(userID)
	if !active {
		return
	}
	var inv models.Invoice
	if err := utils.DB.Preload("Items").Preload("Party").First(&inv, "id = ? AND user_id = ?", invoiceID, userID).Error; err != nil {
		return
	}
	if tax.ParseRegime(inv.TaxRegime) != tax.RegimeVAT || inv.Status == "draft" || inv.Status == "cancelled" {
		return
	}
	id := inv.ID
	doc, err := issueZatcaDocument(userID, zatcaInvoiceFrom(inv, t, z), models.ZatcaDocument{InvoiceID: &id}, inv.TotalAmount)
	if err != nil || doc == nil {
		if err != nil {
			log.Printf("zatca: issue invoice %s: %v", inv.InvoiceNumber, err)
		}
		return
	}
	go func() {
		if err := submitZatcaDocument(doc.ID); err != nil {
			log.Printf("zatca: submit %s: %v", doc.Number, err)
		}
	}()
}

// queueZatcaForSalesReturn issues a credit note for a processed return of a
// ZATCA-issued invoice.
func queueZatcaForSalesReturn(userID, returnID uuid.UUID) {
	t, z, active := zatcaPhase2(userID)
	if !active {
		return
	}
	var ret models.SalesReturn
	if err := utils.DB.Preload("Items").First(&ret, "id = ? AND user_id = ?", returnID, userID).Error; err != nil {
		return
	}
	var existing int64
	utils.DB.Model(&models.ZatcaDocument{}).Where("sales_return_id = ?", ret.ID).Count(&existing)
	if existing > 0 || ret.InvoiceID == uuid.Nil {
		return
	}
	var inv models.Invoice
	if err := utils.DB.Preload("Items").Preload("Party").First(&inv, "id = ? AND user_id = ?", ret.InvoiceID, userID).Error; err != nil {
		return
	}
	if tax.ParseRegime(inv.TaxRegime) != tax.RegimeVAT {
		return
	}
	id := ret.ID
	doc, err := issueZatcaDocument(userID, zatcaCreditNoteFrom(ret, inv, t, z), models.ZatcaDocument{SalesReturnID: &id}, 0)
	if err != nil || doc == nil {
		if err != nil {
			log.Printf("zatca: issue credit note %s: %v", ret.ReturnNumber, err)
		}
		return
	}
	go func() {
		if err := submitZatcaDocument(doc.ID); err != nil {
			log.Printf("zatca: submit %s: %v", doc.Number, err)
		}
	}()
}

// zatcaDocumentFor returns the e-invoice issued for an invoice, if any.
func zatcaDocumentFor(invoiceID uuid.UUID) (models.ZatcaDocument, bool) {
	var d models.ZatcaDocument
	err := utils.DB.Where("invoice_id = ?", invoiceID).Order("created_at DESC").First(&d).Error
	return d, err == nil
}

// zatcaLockedInvoiceError blocks edits to an invoice ZATCA already holds:
// it must be corrected with a credit note (sales return).
func zatcaLockedInvoiceError(invoiceID uuid.UUID) string {
	if d, ok := zatcaDocumentFor(invoiceID); ok && d.Status != zatcaRejected {
		return "This invoice has been issued to ZATCA and can't be changed or cancelled. Create a sales return (credit note) instead."
	}
	return ""
}

// StartZatcaWorker retries pending and failed submissions every two minutes.
func StartZatcaWorker() {
	go func() {
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			processZatcaQueue()
		}
	}()
}

func processZatcaQueue() {
	var docs []models.ZatcaDocument
	utils.DB.Select("id").Where("status IN ? AND attempts < ?", []string{zatcaPending, zatcaFailed}, zatcaMaxAttempts).
		Where("created_at < ?", time.Now().Add(-time.Minute)).
		Order("user_id, icv").Limit(200).Find(&docs)
	for _, d := range docs {
		if err := submitZatcaDocument(d.ID); err != nil {
			log.Printf("zatca worker: %v", err)
		}
	}
}

// zatcaPhase1QR is the QR printed on Saudi invoices that were not stamped.
func zatcaPhase1QR(inv models.Invoice) string {
	t := loadTaxSettings(inv.UserID)
	if !isSaudiVAT(t) && !strings.EqualFold(inv.Currency, "SAR") {
		return ""
	}
	z, _ := loadZatcaSettings(inv.UserID)
	seller := z.SellerName
	if seller == "" {
		var b models.Business
		utils.DB.Select("name").Where("user_id = ?", inv.UserID).First(&b)
		seller = b.Name
	}
	ts := inv.CreatedAt
	if ts.IsZero() {
		ts = inv.Date
	}
	return zatca.QRPhase1(seller, t.VATNumber, ts.In(riyadhTZ), inv.TotalAmount, inv.TaxTotal)
}

// invoiceZatcaQR is the QR to print: the stamped/cleared one when issued,
// else the Phase 1 QR for Saudi VAT invoices.
func invoiceZatcaQR(inv models.Invoice) string {
	if tax.ParseRegime(inv.TaxRegime) != tax.RegimeVAT {
		return ""
	}
	if d, ok := zatcaDocumentFor(inv.ID); ok && d.QR != "" {
		return d.QR
	}
	return zatcaPhase1QR(inv)
}

// ---------------------------------------------------------------------------
// Onboarding
// ---------------------------------------------------------------------------

var (
	reBuilding = regexp.MustCompile(`^\d{4}$`)
	rePostal   = regexp.MustCompile(`^\d{5}$`)
)

func validateZatcaSeller(z models.ZatcaSettings) string {
	switch {
	case strings.TrimSpace(z.SellerName) == "":
		return "Seller legal name is required"
	case strings.TrimSpace(z.IDNumber) == "":
		return "Commercial registration (or other seller ID) is required"
	case strings.TrimSpace(z.Street) == "" || strings.TrimSpace(z.District) == "" || strings.TrimSpace(z.City) == "":
		return "Street, district and city of the national address are required"
	case !reBuilding.MatchString(z.BuildingNumber):
		return "Building number must be 4 digits"
	case !rePostal.MatchString(z.PostalCode):
		return "Postal code must be 5 digits"
	case strings.TrimSpace(z.CommonName) == "" || strings.TrimSpace(z.BranchName) == "":
		return "Unit name and branch name are required"
	}
	return ""
}

// zatcaComplianceSamples are the documents ZATCA must see pass before it
// issues a production CSID for invoice types "1100".
func zatcaComplianceSamples(t models.TaxSettings, z models.ZatcaSettings) []zatca.Invoice {
	rate := tax.StandardVATRate(tax.Context{Country: "SA", DefaultVATRate: t.VATRate})
	now := time.Now().In(riyadhTZ).Add(-time.Minute)
	var out []zatca.Invoice
	for _, simplified := range []bool{false, true} {
		buyer := zatca.Party{Name: "Compliance Test Buyer"}
		if !simplified {
			buyer = zatca.Party{Name: "Compliance Test Buyer", VATNumber: "399999999800003", Street: "King Fahd Road",
				Building: "1111", District: "Al Olaya", City: "Riyadh", PostalCode: "12211", Country: "SA"}
		}
		base := zatca.Invoice{
			Number: "CMP-" + uuid.NewString()[:8], IssueTime: now, Simplified: simplified, Currency: "SAR",
			Supplier: zatcaSupplier(t, z), Customer: buyer, PaymentMeansCode: "10",
			Lines: []zatca.Line{{Name: "Compliance test item", Quantity: 1, NetAmount: 100, Category: zatca.CatStandard, Percent: rate}},
		}
		if !simplified {
			base.SupplyDate = now.Format("2006-01-02")
		}
		for _, tc := range []string{zatca.TypeInvoice, zatca.TypeCreditNote, zatca.TypeDebitNote} {
			d := base
			d.UUID, d.TypeCode = uuid.NewString(), tc
			if tc != zatca.TypeInvoice {
				d.Number = "CMP-" + uuid.NewString()[:8]
				d.BillingReference, d.InstructionNote = base.Number, "Compliance check"
			}
			out = append(out, d)
		}
	}
	return out
}

// onboardZatca runs the full FATOORA onboarding: key + CSR → compliance
// CSID (OTP) → compliance checks → production CSID.
func onboardZatca(ctx context.Context, t models.TaxSettings, z *models.ZatcaSettings, otp string) error {
	env := zatca.ParseEnvironment(z.Environment)
	key, err := zatca.GenerateKey()
	if err != nil {
		return err
	}
	if strings.TrimSpace(z.SerialNumber) == "" {
		z.SerialNumber = "1-TruERP|2-1.0|3-" + uuid.NewString()
	}
	csr, err := zatca.CreateCSR(key, zatca.CSRInput{
		CommonName: z.CommonName, SerialNumber: z.SerialNumber, OrganizationUnit: z.BranchName,
		OrganizationName: z.SellerName, CountryCode: "SA", VATNumber: t.VATNumber,
		InvoiceTypes: nonEmptyString(z.InvoiceTypes, "1100"),
		Location:     strings.TrimSpace(z.BuildingNumber + " " + z.Street + ", " + z.City),
		Industry:     nonEmptyString(z.Industry, "Retail"), Environment: env,
	})
	if err != nil {
		return err
	}
	client := newZatcaClient(env)
	csid, err := client.ComplianceCSID(ctx, csr, otp)
	if err != nil {
		return fmt.Errorf("compliance CSID: %w", err)
	}
	cert, err := zatca.ParseBinarySecurityToken(csid.BinarySecurityToken)
	if err != nil {
		return err
	}
	creds := zatca.Credentials{Token: csid.BinarySecurityToken, Secret: csid.Secret}

	pih := zatca.InitialPIH
	for i, d := range zatcaComplianceSamples(t, *z) {
		d.ICV, d.PIH = int64(i+1), pih
		signed, err := zatca.Sign(d, key, cert, time.Now())
		if err != nil {
			return err
		}
		res, err := client.ComplianceInvoice(ctx, creds, d.UUID, signed.Hash, signed.XML)
		if err != nil {
			return fmt.Errorf("compliance check: %w", err)
		}
		if len(res.ValidationResults.ErrorMessages) > 0 || res.ValidationResults.Status == "ERROR" {
			return fmt.Errorf("compliance check failed: %s", zatcaFirstError(res))
		}
		pih = signed.Hash
	}

	prod, err := client.ProductionCSID(ctx, creds, csid.RequestID.String())
	if err != nil {
		return fmt.Errorf("production CSID: %w", err)
	}
	if _, err := zatca.ParseBinarySecurityToken(prod.BinarySecurityToken); err != nil {
		return err
	}
	keyEnc, err := utils.Encrypt(key.PEM())
	if err != nil {
		return err
	}
	compSecret, _ := utils.Encrypt(csid.Secret)
	prodSecret, err := utils.Encrypt(prod.Secret)
	if err != nil {
		return err
	}
	now := time.Now()
	z.PrivateKeyEnc = keyEnc
	z.ComplianceRequestID = csid.RequestID.String()
	z.ComplianceToken, z.ComplianceSecretEnc = csid.BinarySecurityToken, compSecret
	z.ProductionToken, z.ProductionSecretEnc = prod.BinarySecurityToken, prodSecret
	z.Status, z.StatusDetail, z.OnboardedAt = "onboarded", "", &now
	z.Enabled = true
	return nil
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

type zatcaSettingsResponse struct {
	Settings  models.ZatcaSettings `json:"settings"`
	Available bool                 `json:"available"` // business is on Saudi VAT
	VATNumber string               `json:"vat_number"`
	Counts    map[string]int64     `json:"counts"`
}

func zatcaSettingsPayload(userID uuid.UUID, z models.ZatcaSettings) zatcaSettingsResponse {
	t := loadTaxSettings(userID)
	if z.SellerName == "" {
		var b models.Business
		utils.DB.Select("name").Where("user_id = ?", userID).First(&b)
		z.SellerName = b.Name
	}
	counts := map[string]int64{}
	var rows []struct {
		Status string
		N      int64
	}
	utils.DB.Model(&models.ZatcaDocument{}).Select("status, COUNT(*) AS n").Where("user_id = ?", userID).Group("status").Scan(&rows)
	for _, r := range rows {
		counts[r.Status] = r.N
	}
	return zatcaSettingsResponse{Settings: z, Available: isSaudiVAT(t), VATNumber: t.VATNumber, Counts: counts}
}

// GetZatcaSettings returns the e-invoicing setup and document counts.
func GetZatcaSettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	z, _ := loadZatcaSettings(userID)
	c.JSON(http.StatusOK, zatcaSettingsPayload(userID, z))
}

// UpdateZatcaSettings saves seller and unit details. The unit's identity is
// locked once onboarded (reset onboarding to change it).
func UpdateZatcaSettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in models.ZatcaSettings
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	z, exists := loadZatcaSettings(userID)
	if !exists {
		z.ID = uuid.New()
	}
	onboarded := z.Status == "onboarded"
	trim := strings.TrimSpace
	z.SellerName, z.IDNumber, z.Street, z.District, z.City = trim(in.SellerName), trim(in.IDNumber), trim(in.Street), trim(in.District), trim(in.City)
	z.IDScheme = strings.ToUpper(nonEmptyString(trim(in.IDScheme), "CRN"))
	z.BuildingNumber, z.PostalCode = trim(in.BuildingNumber), trim(in.PostalCode)
	z.Industry = trim(in.Industry)
	for _, p := range []*string{&in.ZeroRatedCode, &in.ExportCode, &in.ExemptCode} {
		*p = strings.ToUpper(trim(*p))
		if *p != "" {
			if _, ok := vatexReasons[*p]; !ok {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown exemption code " + *p})
				return
			}
		}
	}
	z.ZeroRatedCode = nonEmptyString(in.ZeroRatedCode, "VATEX-SA-35")
	z.ExportCode = nonEmptyString(in.ExportCode, "VATEX-SA-32")
	z.ExemptCode = nonEmptyString(in.ExemptCode, "VATEX-SA-29")
	if !onboarded {
		z.CommonName, z.BranchName = trim(in.CommonName), trim(in.BranchName)
		z.Environment = string(zatca.ParseEnvironment(in.Environment))
	}
	if onboarded {
		z.Enabled = in.Enabled
	}
	if err := utils.DB.Save(&z).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save e-invoicing settings"})
		return
	}
	c.JSON(http.StatusOK, zatcaSettingsPayload(userID, z))
}

// OnboardZatca registers the e-invoicing unit with ZATCA using an OTP from
// the FATOORA portal.
func OnboardZatca(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in struct {
		OTP string `json:"otp"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !regexp.MustCompile(`^\d{6}$`).MatchString(strings.TrimSpace(in.OTP)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter the 6-digit OTP from the FATOORA portal"})
		return
	}
	t := loadTaxSettings(userID)
	if !isSaudiVAT(t) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ZATCA e-invoicing is for businesses on Saudi Arabia VAT"})
		return
	}
	z, exists := loadZatcaSettings(userID)
	if !exists {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Save the seller and unit details first"})
		return
	}
	if z.Status == "onboarded" {
		c.JSON(http.StatusConflict, gin.H{"error": "This unit is already onboarded"})
		return
	}
	if msg := validateZatcaSeller(z); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	mu := zatcaLock(userID)
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()
	if err := onboardZatca(ctx, t, &z, strings.TrimSpace(in.OTP)); err != nil {
		z.Status, z.StatusDetail = "failed", err.Error()
		utils.DB.Save(&z)
		c.JSON(http.StatusBadGateway, gin.H{"error": "ZATCA onboarding failed: " + err.Error()})
		return
	}
	if err := utils.DB.Save(&z).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Onboarded, but saving the credentials failed"})
		return
	}
	c.JSON(http.StatusOK, zatcaSettingsPayload(userID, z))
}

// ResetZatcaOnboarding forgets the unit's credentials so it can be onboarded
// again (e.g. to move from simulation to production). The hash chain
// continues.
func ResetZatcaOnboarding(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	z, exists := loadZatcaSettings(userID)
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "Nothing to reset"})
		return
	}
	z.Enabled, z.Status, z.StatusDetail = false, "not_onboarded", ""
	z.PrivateKeyEnc, z.ComplianceRequestID, z.ComplianceToken, z.ComplianceSecretEnc = "", "", "", ""
	z.ProductionToken, z.ProductionSecretEnc, z.OnboardedAt = "", "", nil
	utils.DB.Save(&z)
	c.JSON(http.StatusOK, zatcaSettingsPayload(userID, z))
}

// ListZatcaDocuments lists issued e-invoices, newest first.
func ListZatcaDocuments(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	q := utils.DB.Where("user_id = ?", userID)
	if st := c.Query("status"); st != "" {
		q = q.Where("status = ?", st)
	}
	var docs []models.ZatcaDocument
	q.Order("icv DESC").Limit(200).Find(&docs)
	c.JSON(http.StatusOK, docs)
}

// RetryZatcaDocument resubmits a failed or pending document now.
func RetryZatcaDocument(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var doc models.ZatcaDocument
	if err := utils.DB.Where("id = ? AND user_id = ?", c.Param("id"), userID).First(&doc).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Document not found"})
		return
	}
	if doc.Status != zatcaPending && doc.Status != zatcaFailed {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Only pending or failed documents can be resubmitted"})
		return
	}
	_ = submitZatcaDocument(doc.ID)
	utils.DB.First(&doc, "id = ?", doc.ID)
	c.JSON(http.StatusOK, doc)
}

// DownloadZatcaXML returns the signed (or, for standard invoices, cleared) XML.
func DownloadZatcaXML(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var doc models.ZatcaDocument
	if err := utils.DB.Where("id = ? AND user_id = ?", c.Param("id"), userID).First(&doc).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Document not found"})
		return
	}
	xml := doc.XML
	if doc.ClearedXML != "" {
		xml = doc.ClearedXML
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.xml"`, strings.ReplaceAll(doc.Number, "/", "-")))
	c.Data(http.StatusOK, "application/xml; charset=utf-8", []byte(xml))
}

// GetInvoiceZatca returns an invoice's e-invoicing status and printable QR.
func GetInvoiceZatca(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var inv models.Invoice
	if err := utils.DB.Where("id = ? AND user_id = ?", c.Param("id"), userID).First(&inv).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}
	out := gin.H{"qr": invoiceZatcaQR(inv)}
	if d, ok := zatcaDocumentFor(inv.ID); ok {
		out["document"] = d
	}
	c.JSON(http.StatusOK, out)
}
