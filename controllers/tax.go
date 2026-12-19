package controllers

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

// loadTaxSettings returns the business's tax settings. A business that never
// configured tax gets Regime "none" (tax-free billing, the historical default).
func loadTaxSettings(userID uuid.UUID) models.TaxSettings {
	var s models.TaxSettings
	if err := utils.DB.Where("user_id = ?", userID).First(&s).Error; err != nil {
		return models.TaxSettings{UserID: userID, Regime: string(tax.RegimeNone), GSTScheme: tax.GSTRegular}
	}
	s.Regime = string(tax.ParseRegime(s.Regime))
	if s.GSTScheme != tax.GSTComposition {
		s.GSTScheme = tax.GSTRegular
	}
	return s
}

// sellerGSTState is the business's GST state code (profile, else GSTIN prefix).
func sellerGSTState(userID uuid.UUID) string {
	var b models.Business
	if err := utils.DB.Select("state_code", "gstin", "state").Where("user_id = ?", userID).First(&b).Error; err != nil {
		return ""
	}
	if code := strings.TrimSpace(b.StateCode); code != "" {
		return code
	}
	if code := utils.GetStateCodeFromGSTIN(b.GSTIN); code != "" {
		if _, ok := utils.StateCodes[code]; ok {
			return code
		}
	}
	return stateCodeFromName(b.State)
}

// salesTax is the resolved tax treatment of one outward document.
type salesTax struct {
	Ctx           tax.Context
	Regime        string
	Currency      string
	PlaceOfSupply string
	InvoiceType   string
}

var errCompositionInterState = errors.New("Composition dealers cannot make inter-state outward supplies")

// resolveSalesTax decides how an invoice/quotation is taxed. The regime always
// comes from the server-side settings, never from the client.
//
//   - none: unchanged legacy behaviour (client's is_inter_state and place of
//     supply, document type as sent).
//   - gst: place of supply = buyer's state (else seller's); inter-state is
//     derived from it. Composition dealers issue bills of supply and may not
//     supply inter-state.
//   - vat: place of supply = requested region if valid, else the business's
//     establishment region (UAE emirate). Documents are tax invoices.
func resolveSalesTax(userID uuid.UUID, party models.Party, requestedPOS string, requestedInter, reverseCharge bool, invoiceType string) (salesTax, error) {
	return resolveSalesTaxWith(userID, loadTaxSettings(userID), party, requestedPOS, requestedInter, reverseCharge, invoiceType)
}

// resolveSalesTaxFor re-resolves an existing document under the regime it was
// issued with, so editing an old tax-free invoice after the business switched
// to VAT does not silently add VAT. Legacy rows (empty regime) are "none".
func resolveSalesTaxFor(userID uuid.UUID, storedRegime string, party models.Party, requestedPOS string, requestedInter, reverseCharge bool, invoiceType string) (salesTax, error) {
	s := loadTaxSettings(userID)
	s.Regime = string(tax.ParseRegime(storedRegime))
	return resolveSalesTaxWith(userID, s, party, requestedPOS, requestedInter, reverseCharge, invoiceType)
}

func resolveSalesTaxWith(userID uuid.UUID, s models.TaxSettings, party models.Party, requestedPOS string, requestedInter, reverseCharge bool, invoiceType string) (salesTax, error) {
	regime := tax.ParseRegime(s.Regime)
	out := salesTax{
		Regime:      string(regime),
		Currency:    tax.CurrencyFor(regime, s.Country),
		InvoiceType: strings.TrimSpace(invoiceType),
	}
	requestedPOS = strings.TrimSpace(requestedPOS)

	switch regime {
	case tax.RegimeVAT:
		out.Ctx = tax.Context{Regime: regime, Country: s.Country, DefaultVATRate: s.VATRate, ReverseCharge: reverseCharge}
		profile, _ := tax.ProfileFor(s.Country)
		out.PlaceOfSupply = strings.ToUpper(s.Region)
		if requestedPOS != "" && profile.HasRegion(requestedPOS) {
			out.PlaceOfSupply = strings.ToUpper(requestedPOS)
		}
		if out.InvoiceType == "" || out.InvoiceType == "bill_of_supply" {
			out.InvoiceType = "tax_invoice"
		}

	case tax.RegimeGST:
		seller := sellerGSTState(userID)
		pos := requestedPOS
		if pos == "" {
			pos = utils.DeterminePlaceOfSupply(partyStateCode(party), seller)
		}
		inter := requestedInter || (pos != "" && seller != "" && pos != seller)
		out.PlaceOfSupply = pos
		out.Ctx = tax.Context{Regime: regime, GSTScheme: s.GSTScheme, InterState: inter, ReverseCharge: reverseCharge}
		if out.Ctx.IsComposition() {
			if inter {
				return out, errCompositionInterState
			}
			out.InvoiceType = "bill_of_supply"
		} else if out.InvoiceType == "" || out.InvoiceType == "bill_of_supply" {
			out.InvoiceType = "tax_invoice"
		}

	default:
		pos := requestedPOS
		if pos == "" {
			pos = utils.DeterminePlaceOfSupply(partyStateCode(party), sellerGSTState(userID))
		}
		out.PlaceOfSupply = pos
		out.Ctx = tax.Context{Regime: tax.RegimeNone, InterState: requestedInter}
	}
	return out, nil
}

// purchaseTaxContext is the engine context for an inward document.
// Under "none" purchases keep their historical behaviour: the supplier's
// line rates are charged as entered (modelled as a GST context).
func purchaseTaxContext(userID uuid.UUID, reverseCharge bool) (tax.Context, models.TaxSettings) {
	s := loadTaxSettings(userID)
	switch tax.ParseRegime(s.Regime) {
	case tax.RegimeVAT:
		return tax.Context{Regime: tax.RegimeVAT, Country: s.Country, DefaultVATRate: s.VATRate, ReverseCharge: reverseCharge}, s
	default:
		// GST purchases (including from composition dealers' suppliers) carry
		// the supplier's rate; a composition dealer cannot claim it as ITC,
		// which the reports handle.
		return tax.Context{Regime: tax.RegimeGST, GSTScheme: tax.GSTRegular, ReverseCharge: reverseCharge}, s
	}
}

type taxSettingsResponse struct {
	Settings         models.TaxSettings `json:"settings"`
	Currency         string             `json:"currency"`
	CurrencySymbol   string             `json:"currency_symbol"`
	TaxLabel         string             `json:"tax_label"`
	NumberLabel      string             `json:"number_label"`
	StandardRate     float64            `json:"standard_rate"`
	Profile          *tax.Profile       `json:"profile,omitempty"`
	Profiles         []tax.Profile      `json:"profiles"`
	CompositionRates map[string]float64 `json:"composition_rates"`
	BusinessGSTIN    string             `json:"business_gstin"`
	BusinessState    string             `json:"business_state_code"`
}

func buildTaxSettingsResponse(userID uuid.UUID, storeID *uuid.UUID, s models.TaxSettings) taxSettingsResponse {
	regime := tax.ParseRegime(s.Regime)
	resp := taxSettingsResponse{
		Settings:         s,
		Currency:         tax.CurrencyFor(regime, s.Country),
		Profiles:         tax.Profiles(),
		CompositionRates: tax.CompositionRates,
	}
	resp.CurrencySymbol = tax.CurrencySymbol(resp.Currency)
	// GST registration as printed on documents: the active store's, else
	// the business profile's.
	seller := resolveSellerBusiness(userID, storeID)
	resp.BusinessGSTIN = seller.GSTIN
	resp.BusinessState = seller.StateCode
	switch regime {
	case tax.RegimeVAT:
		if p, ok := tax.ProfileFor(s.Country); ok {
			resp.Profile = &p
			resp.TaxLabel = p.TaxLabel
			resp.NumberLabel = p.NumberLabel
		}
		resp.StandardRate = tax.StandardVATRate(tax.Context{Country: s.Country, DefaultVATRate: s.VATRate})
	case tax.RegimeGST:
		resp.TaxLabel = "GST"
		resp.NumberLabel = "GSTIN"
	default:
		resp.TaxLabel = "Tax"
	}
	return resp
}

// GetTaxSettings returns the tax configuration plus the presentation details
// (currency, labels) every billing screen needs.
func GetTaxSettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	c.JSON(http.StatusOK, buildTaxSettingsResponse(userID, taxStoreID(c), loadTaxSettings(userID)))
}

// GetTaxProfiles lists supported VAT countries.
func GetTaxProfiles(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"profiles": tax.Profiles(), "composition_rates": tax.CompositionRates})
}

type taxSettingsInput struct {
	Regime              string     `json:"regime"`
	GSTScheme           string     `json:"gst_scheme"`
	CompositionCategory string     `json:"composition_category"`
	CompositionFrom     *time.Time `json:"composition_from"`
	Country             string     `json:"country"`
	VATNumber           string     `json:"vat_number"`
	Region              string     `json:"region"`
	VATRate             *float64   `json:"vat_rate"`
	EffectiveFrom       *time.Time `json:"effective_from"`
	// GST registration lives with the other tax settings; it is stored on
	// the business profile (printed on invoices). Omitted = unchanged.
	GSTIN     *string `json:"gstin"`
	StateCode *string `json:"state_code"`
}

// normalizeGSTRegistration validates the GSTIN / state code sent with the
// tax settings, deriving the state code from the GSTIN when not given.
func normalizeGSTRegistration(in *taxSettingsInput) string {
	if in.GSTIN != nil {
		g := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(*in.GSTIN), " ", ""))
		if g != "" && !utils.ValidateGSTIN(g) {
			return "Enter a valid 15-character GSTIN"
		}
		in.GSTIN = &g
		if g != "" && (in.StateCode == nil || strings.TrimSpace(*in.StateCode) == "") {
			code := utils.GetStateCodeFromGSTIN(g)
			in.StateCode = &code
		}
	}
	if in.StateCode != nil {
		code := strings.TrimSpace(*in.StateCode)
		if code != "" {
			if _, ok := utils.StateCodes[code]; !ok {
				return "Enter a valid GST state code (e.g. 27)"
			}
		}
		in.StateCode = &code
	}
	return ""
}

// validateTaxSettings normalises input into s, returning a user-facing error.
func validateTaxSettings(userID uuid.UUID, in taxSettingsInput, s *models.TaxSettings) string {
	regime := strings.ToLower(strings.TrimSpace(in.Regime))
	switch regime {
	case "none", "gst", "vat":
	default:
		return "regime must be none, gst or vat"
	}
	s.Regime = regime

	switch tax.Regime(regime) {
	case tax.RegimeGST:
		scheme := strings.ToLower(strings.TrimSpace(in.GSTScheme))
		if scheme == "" {
			scheme = tax.GSTRegular
		}
		if scheme != tax.GSTRegular && scheme != tax.GSTComposition {
			return "gst_scheme must be regular or composition"
		}
		s.GSTScheme = scheme
		if scheme == tax.GSTComposition {
			cat := strings.ToLower(strings.TrimSpace(in.CompositionCategory))
			if cat == "" {
				cat = "trader"
			}
			if _, ok := tax.CompositionRates[cat]; !ok {
				return "composition_category must be manufacturer, trader, restaurant or service"
			}
			s.CompositionCategory = cat
			if in.CompositionFrom != nil {
				s.CompositionFrom = in.CompositionFrom
			} else if s.CompositionFrom == nil {
				now := time.Now().UTC()
				s.CompositionFrom = &now
			}
		}
		if in.GSTIN == nil { // not sent: check the stored one
			var b models.Business
			if utils.DB.Select("gstin").Where("user_id = ?", userID).First(&b).Error == nil && strings.TrimSpace(b.GSTIN) != "" {
				if !utils.ValidateGSTIN(b.GSTIN) {
					return "The saved GSTIN is not valid. Correct it before enabling GST."
				}
			}
		}

	case tax.RegimeVAT:
		country := strings.ToUpper(strings.TrimSpace(in.Country))
		if country == "" {
			country = "AE"
		}
		profile, ok := tax.ProfileFor(country)
		if !ok {
			return "VAT is supported for AE, SA, OM and BH"
		}
		s.Country = country
		num := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(in.VATNumber), " ", ""))
		if num == "" {
			return profile.NumberLabel + " is required to charge VAT"
		}
		if !profile.ValidNumber(num) {
			return "Invalid " + profile.NumberLabel + " (" + profile.NumberHint + ")"
		}
		s.VATNumber = num
		region := strings.ToUpper(strings.TrimSpace(in.Region))
		if len(profile.Regions) > 0 {
			if !profile.HasRegion(region) {
				return profile.RegionLabel + " is required"
			}
		} else {
			region = ""
		}
		s.Region = region
		if in.VATRate != nil {
			if *in.VATRate < 0 || *in.VATRate > 100 {
				return "vat_rate must be between 0 and 100"
			}
			s.VATRate = *in.VATRate
		}
	}
	return ""
}

// UpdateTaxSettings saves the business's tax configuration.
func UpdateTaxSettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in taxSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var s models.TaxSettings
	err := utils.DB.Where("user_id = ?", userID).First(&s).Error
	isNew := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !isNew {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load tax settings"})
		return
	}
	prevRegime := tax.ParseRegime(s.Regime)
	if isNew {
		s = models.TaxSettings{ID: uuid.New(), UserID: userID}
	}
	if msg := normalizeGSTRegistration(&in); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if msg := validateTaxSettings(userID, in, &s); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if in.EffectiveFrom != nil {
		s.EffectiveFrom = in.EffectiveFrom
	} else if isNew || prevRegime != tax.ParseRegime(s.Regime) {
		now := time.Now().UTC()
		s.EffectiveFrom = &now
	}
	s.UpdatedBy = actorName(c)

	if err := utils.DB.Save(&s).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save tax settings"})
		return
	}
	if regUpdates := map[string]interface{}{}; in.GSTIN != nil || in.StateCode != nil {
		if in.GSTIN != nil {
			regUpdates["gstin"] = *in.GSTIN
		}
		if in.StateCode != nil {
			regUpdates["state_code"] = *in.StateCode
		}
		// Same scoping as the business profile: the active store's seller
		// identity, else the business.
		if store, ok := requestStore(c); ok {
			utils.DB.Model(&store).Updates(regUpdates)
		} else {
			if _, err := ensureBusinessForUser(userID); err == nil {
				utils.DB.Model(&models.Business{}).Where("user_id = ?", userID).Updates(regUpdates)
			}
		}
	}
	forgetMoney(userID)
	c.JSON(http.StatusOK, buildTaxSettingsResponse(userID, taxStoreID(c), s))
}

// CalculateDocumentTax previews a document's tax under the business's regime,
// so clients can show the exact totals the server will save.
func CalculateDocumentTax(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in struct {
		PartyID       *uuid.UUID `json:"party_id"`
		PlaceOfSupply string     `json:"place_of_supply"`
		IsInterState  bool       `json:"is_inter_state"`
		ReverseCharge bool       `json:"reverse_charge"`
		Direction     string     `json:"direction"` // sale (default) | purchase
		Items         []struct {
			Quantity    float64 `json:"quantity"`
			UnitPrice   float64 `json:"unit_price"`
			Discount    float64 `json:"discount"`
			TaxRate     float64 `json:"tax_rate"`
			CessRate    float64 `json:"cess_rate"`
			TaxCategory string  `json:"tax_category"`
		} `json:"items"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	lines := make([]tax.Line, 0, len(in.Items))
	for _, it := range in.Items {
		lines = append(lines, tax.Line{Quantity: it.Quantity, UnitPrice: it.UnitPrice, DiscountPct: it.Discount, TaxRate: it.TaxRate, CessRate: it.CessRate, Category: it.TaxCategory})
	}

	if in.Direction == "purchase" {
		ctx, _ := purchaseTaxContext(userID, in.ReverseCharge)
		c.JSON(http.StatusOK, gin.H{"regime": ctx.Regime, "result": tax.Compute(ctx, lines)})
		return
	}
	var party models.Party
	if in.PartyID != nil && *in.PartyID != uuid.Nil {
		utils.DB.Where("user_id = ? AND id = ?", userID, *in.PartyID).First(&party)
	}
	st, err := resolveSalesTax(userID, party, in.PlaceOfSupply, in.IsInterState, in.ReverseCharge, "")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"regime":          st.Regime,
		"currency":        st.Currency,
		"place_of_supply": st.PlaceOfSupply,
		"is_inter_state":  st.Ctx.InterState,
		"invoice_type":    st.InvoiceType,
		"result":          tax.Compute(st.Ctx, lines),
	})
}

// applyTaxLine copies an engine line result onto an invoice item.
func applyTaxLine(item *models.InvoiceItem, lr tax.LineResult) {
	item.TaxRate = lr.TaxRate
	item.TaxCategory = lr.Category
	item.TaxAmount = lr.Tax
	item.CGST = lr.CGST
	item.SGST = lr.SGST
	item.IGST = lr.IGST
	item.CessRate = lr.CessRate
	item.CessAmount = lr.Cess
	item.Total = lr.Total
}

// loadProductTaxCategories maps product id -> VAT category for the given
// lines. Only VAT uses categories, so other regimes skip the query.
func loadProductTaxCategories(userID uuid.UUID, regime string, ids []*uuid.UUID) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	if tax.ParseRegime(regime) != tax.RegimeVAT {
		return out
	}
	var want []uuid.UUID
	for _, id := range ids {
		if id != nil && *id != uuid.Nil {
			want = append(want, *id)
		}
	}
	if len(want) == 0 {
		return out
	}
	var rows []struct {
		ID          uuid.UUID
		TaxCategory string
	}
	utils.DB.Model(&models.Product{}).Select("id", "tax_category").
		Where("user_id = ? AND id IN ?", userID, want).Scan(&rows)
	for _, r := range rows {
		out[r.ID] = r.TaxCategory
	}
	return out
}

// lineTaxCategory prefers the category sent on the line, else the product's.
func lineTaxCategory(sent string, productID *uuid.UUID, byProduct map[uuid.UUID]string) string {
	if cat := tax.NormalizeCategory(sent); cat != "" {
		return cat
	}
	if productID != nil {
		return tax.NormalizeCategory(byProduct[*productID])
	}
	return ""
}

// roundDocumentTotal rounds a document total. Legacy/GST keep their existing
// rule (whole rupee when wholeUnits); VAT documents round to the currency's
// minor unit (fils/baisa) since GCC invoices are not rounded to whole units.
func roundDocumentTotal(total float64, regime string, currency string, wholeUnits bool) float64 {
	if tax.ParseRegime(regime) == tax.RegimeVAT {
		return tax.RoundTo(total, tax.CurrencyDecimals(currency))
	}
	if wholeUnits {
		return math.Round(total)
	}
	return math.Round(total*100) / 100
}

// quotationLine is one estimate line plus its tax input.
type quotationLine struct {
	ProductID   *uuid.UUID
	Description string
	Unit        string
	HSNCode     string
	SACCode     string
	BatchNo     string
	ExpDate     *time.Time
	TaxCategory string
	Line        tax.Line
}

// applyQuotationTax rebuilds a quotation's items and totals with the engine.
func applyQuotationTax(userID uuid.UUID, q *models.Quotation, st salesTax, lines []quotationLine) {
	ids := make([]*uuid.UUID, 0, len(lines))
	for _, l := range lines {
		ids = append(ids, l.ProductID)
	}
	cats := loadProductTaxCategories(userID, st.Regime, ids)
	taxLines := make([]tax.Line, len(lines))
	for i, l := range lines {
		taxLines[i] = l.Line
		taxLines[i].Category = lineTaxCategory(l.TaxCategory, l.ProductID, cats)
	}
	res := tax.ComputeDocument(st.Ctx, taxLines, q.QuotationDiscount, q.AdditionalCharges)

	q.TaxRegime = st.Regime
	q.Currency = st.Currency
	q.PlaceOfSupply = st.PlaceOfSupply
	q.IsInterState = st.Ctx.InterState
	q.Items = make([]models.QuotationItem, 0, len(lines))
	for i, l := range lines {
		lr := res.Lines[i]
		q.Items = append(q.Items, models.QuotationItem{
			ID:          uuid.New(),
			QuotationID: q.ID,
			ProductID:   l.ProductID,
			Description: l.Description,
			Quantity:    l.Line.Quantity,
			Unit:        l.Unit,
			UnitPrice:   l.Line.UnitPrice,
			Discount:    l.Line.DiscountPct,
			TaxRate:     lr.TaxRate,
			TaxCategory: lr.Category,
			TaxAmount:   lr.Tax,
			CGST:        lr.CGST,
			SGST:        lr.SGST,
			IGST:        lr.IGST,
			Total:       lr.Taxable + lr.Tax, // estimates carry no cess
			HSNCode:     l.HSNCode,
			SACCode:     l.SACCode,
			BatchNo:     strings.TrimSpace(l.BatchNo),
			ExpDate:     l.ExpDate,
		})
	}
	total := res.GrandTotal - res.CessTotal // estimates carry no cess
	rounded := roundDocumentTotal(total, st.Regime, st.Currency, false)
	q.SubTotal = res.SubTotal
	q.DiscountTotal = res.DiscountTotal
	q.TaxTotal = res.TaxTotal
	q.CGSTTotal = res.CGSTTotal
	q.SGSTTotal = res.SGSTTotal
	q.IGSTTotal = res.IGSTTotal
	q.RoundOff = rounded - total
	q.TotalAmount = rounded
}

// purchaseLineTax computes one purchase line. A tax-exempt bill charges no
// tax on any line (historical behaviour); otherwise the engine applies the
// regime: GST/none charge the supplier's line rate as entered, VAT applies
// the line's category at the business's VAT rate.
func purchaseLineTax(ctx tax.Context, exempt bool, qty, unitPrice, discountPct, rate float64, category string) tax.LineResult {
	line := tax.Line{Quantity: qty, UnitPrice: unitPrice, DiscountPct: discountPct, TaxRate: rate, Category: category}
	if exempt {
		if ctx.Regime == tax.RegimeVAT {
			if tax.NormalizeCategory(category) == "" || tax.NormalizeCategory(category) == tax.CategoryStandard {
				line.Category = tax.CategoryExempt
			}
		} else {
			line.TaxRate = 0
		}
	}
	return tax.Compute(ctx, []tax.Line{line}).Lines[0]
}

// taxStoreID is the request's active store, for store-scoped registration.
func taxStoreID(c *gin.Context) *uuid.UUID {
	if id, ok := currentStoreID(c); ok {
		return &id
	}
	return nil
}
