package zatca

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// BaseURL is the FATOORA gateway for an environment.
func (e Environment) BaseURL() string {
	switch e {
	case EnvProduction:
		return "https://gw-fatoora.zatca.gov.sa/e-invoicing/core"
	case EnvSimulation:
		return "https://gw-fatoora.zatca.gov.sa/e-invoicing/simulation"
	default:
		return "https://gw-fatoora.zatca.gov.sa/e-invoicing/developer-portal"
	}
}

// ParseEnvironment normalizes a stored value (default: developer).
func ParseEnvironment(s string) Environment {
	switch Environment(strings.ToLower(strings.TrimSpace(s))) {
	case EnvProduction:
		return EnvProduction
	case EnvSimulation:
		return EnvSimulation
	default:
		return EnvDeveloper
	}
}

// Client calls the FATOORA APIs.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

// NewClient returns a client for an environment.
func NewClient(env Environment) *Client {
	return &Client{BaseURL: env.BaseURL(), HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Credentials are a CSID: the binary security token and its secret.
type Credentials struct {
	Token  string
	Secret string
}

// CSIDResponse is returned by the compliance and production CSID APIs.
type CSIDResponse struct {
	RequestID           json.Number `json:"requestID"`
	DispositionMessage  string      `json:"dispositionMessage"`
	BinarySecurityToken string      `json:"binarySecurityToken"`
	Secret              string      `json:"secret"`
	Errors              any         `json:"errors,omitempty"`
}

// Message is one validation result line.
type Message struct {
	Type     string `json:"type"`
	Code     string `json:"code"`
	Category string `json:"category"`
	Message  string `json:"message"`
	Status   string `json:"status"`
}

// ValidationResults groups ZATCA's validation messages.
type ValidationResults struct {
	InfoMessages    []Message `json:"infoMessages"`
	WarningMessages []Message `json:"warningMessages"`
	ErrorMessages   []Message `json:"errorMessages"`
	Status          string    `json:"status"` // PASS, WARNING, ERROR
}

// SubmitResponse is returned by the reporting, clearance and compliance
// invoice APIs.
type SubmitResponse struct {
	ValidationResults ValidationResults `json:"validationResults"`
	ReportingStatus   string            `json:"reportingStatus"` // REPORTED, NOT_REPORTED
	ClearanceStatus   string            `json:"clearanceStatus"` // CLEARED, NOT_CLEARED
	ClearedInvoice    string            `json:"clearedInvoice"`  // base64 XML (clearance)
	HTTPStatus        int               `json:"-"`
	Raw               string            `json:"-"`
}

// Accepted reports whether ZATCA accepted the document (with or without
// warnings).
func (r SubmitResponse) Accepted() bool {
	return r.ReportingStatus == "REPORTED" || r.ClearanceStatus == "CLEARED" ||
		(r.ValidationResults.Status != "" && r.ValidationResults.Status != "ERROR" && r.ReportingStatus == "" && r.ClearanceStatus == "")
}

// APIError is a non-success HTTP response.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := e.Body
	if len(body) > 500 {
		body = body[:500] + "…"
	}
	return fmt.Sprintf("zatca: HTTP %d: %s", e.Status, body)
}

func (c *Client) do(ctx context.Context, path string, headers map[string]string, creds *Credentials, body any, out any) (int, string, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("Accept-Version", "V2")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if creds != nil {
		req.SetBasicAuth(creds.Token, creds.Secret)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("zatca: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if len(raw) > 0 && out != nil {
		_ = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, string(raw), nil
}

// ComplianceCSID requests a compliance certificate for a CSR using the
// taxpayer's OTP from the FATOORA portal.
func (c *Client) ComplianceCSID(ctx context.Context, csrPEM, otp string) (CSIDResponse, error) {
	var out CSIDResponse
	status, raw, err := c.do(ctx, "/compliance", map[string]string{"OTP": otp}, nil,
		map[string]string{"csr": base64.StdEncoding.EncodeToString([]byte(csrPEM))}, &out)
	if err != nil {
		return out, err
	}
	if status/100 != 2 || out.BinarySecurityToken == "" {
		return out, &APIError{Status: status, Body: raw}
	}
	return out, nil
}

// ProductionCSID exchanges a compliance request for a production
// certificate (after the compliance checks pass).
func (c *Client) ProductionCSID(ctx context.Context, compliance Credentials, requestID string) (CSIDResponse, error) {
	var out CSIDResponse
	status, raw, err := c.do(ctx, "/production/csids", nil, &compliance,
		map[string]string{"compliance_request_id": requestID}, &out)
	if err != nil {
		return out, err
	}
	if status/100 != 2 || out.BinarySecurityToken == "" {
		return out, &APIError{Status: status, Body: raw}
	}
	return out, nil
}

type submitBody struct {
	InvoiceHash string `json:"invoiceHash"`
	UUID        string `json:"uuid"`
	Invoice     string `json:"invoice"`
}

func (c *Client) submit(ctx context.Context, path string, headers map[string]string, creds Credentials, uuid, hash, xml string) (SubmitResponse, error) {
	var out SubmitResponse
	status, raw, err := c.do(ctx, path, headers, &creds,
		submitBody{InvoiceHash: hash, UUID: uuid, Invoice: base64.StdEncoding.EncodeToString([]byte(xml))}, &out)
	out.HTTPStatus, out.Raw = status, raw
	if err != nil {
		return out, err
	}
	// 200 accepted, 202 accepted with warnings, 400 rejected (body has the
	// validation results), others are gateway / auth failures.
	if status != http.StatusOK && status != http.StatusAccepted && status != http.StatusBadRequest {
		return out, &APIError{Status: status, Body: raw}
	}
	return out, nil
}

// ComplianceInvoice runs a document through the compliance checks.
func (c *Client) ComplianceInvoice(ctx context.Context, creds Credentials, uuid, hash, xml string) (SubmitResponse, error) {
	return c.submit(ctx, "/compliance/invoices", nil, creds, uuid, hash, xml)
}

// Report submits a simplified (B2C) document within 24 hours of issue.
func (c *Client) Report(ctx context.Context, creds Credentials, uuid, hash, xml string) (SubmitResponse, error) {
	return c.submit(ctx, "/invoices/reporting/single", map[string]string{"Clearance-Status": "0"}, creds, uuid, hash, xml)
}

// Clear submits a standard (B2B) document for real-time clearance.
func (c *Client) Clear(ctx context.Context, creds Credentials, uuid, hash, xml string) (SubmitResponse, error) {
	return c.submit(ctx, "/invoices/clearance/single", map[string]string{"Clearance-Status": "1"}, creds, uuid, hash, xml)
}
