package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// "customer" toolset — for customer-facing bots on WhatsApp / Telegram.
//
// Every tool acts for ONE customer, identified by customer_identity, which the
// agent platform fills from the messaging channel's verified identity
// (Goosebot: pin customer_identity = {{contact.verified_identity}}). The
// connection must use an OAuth client whose only scope is "customer": the
// backend swaps it, plus the identity, for a 15-minute portal token for that
// single party, and the portal API filters every query by that party.

type identity struct{ kind, value string }

// parseIdentity reads "telegram:<id>,phone:<+number>", Telegram first.
func parseIdentity(raw string) []identity {
	var out []identity
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		i := strings.Index(part, ":")
		if i <= 0 {
			continue
		}
		kind := strings.ToLower(part[:i])
		value := strings.TrimSpace(part[i+1:])
		if (kind == "telegram" || kind == "phone") && value != "" {
			out = append(out, identity{kind, value})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].kind == "telegram" && out[b].kind != "telegram" })
	return out
}

type customerNotIdentified struct{ msg string }

func (e *customerNotIdentified) Error() string { return e.msg }

type cachedCustomer struct {
	token string
	until time.Time
}

var customerTokens = struct {
	sync.Mutex
	m map[string]cachedCustomer
}{m: map[string]cachedCustomer{}}

func hashKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

// customerClient exchanges the agent token + identity for a portal token.
func customerClient(ctx context.Context, tc *toolContext, rawIdentity string) (*apiClient, error) {
	ids := parseIdentity(rawIdentity)
	if len(ids) == 0 {
		return nil, &customerNotIdentified{"The customer's identity is not available in this chat."}
	}
	agentToken, _, _ := tc.api.snapshot()
	key := hashKey(agentToken, rawIdentity)
	customerTokens.Lock()
	hit, ok := customerTokens.m[key]
	customerTokens.Unlock()
	if ok && hit.until.After(time.Now()) {
		return tc.api.withToken(hit.token), nil
	}

	ambiguous := false
	for _, id := range ids {
		body := map[string]any{"phone": id.value}
		if id.kind == "telegram" {
			body = map[string]any{"telegram_user_id": id.value}
		}
		data, err := tc.api.post(ctx, "/api/v1/oauth/customer-token", body)
		if err != nil {
			var ae *APIError
			if errors.As(err, &ae) {
				switch ae.Status {
				case http.StatusNotFound:
					continue
				case http.StatusConflict:
					ambiguous = true
					continue
				case http.StatusUnauthorized, http.StatusForbidden:
					return nil, errors.New("This connection is not allowed to act for customers. The MCP server must be connected with an OAuth client whose scope is 'customer'.")
				}
			}
			return nil, err
		}
		r := decodeObject(data)
		token := str(r["access_token"])
		ttl, _ := toFloat(r["expires_in"])
		if ttl-60 > 60 {
			ttl -= 60
		} else {
			ttl = 60
		}
		customerTokens.Lock()
		customerTokens.m[key] = cachedCustomer{token: token, until: time.Now().Add(time.Duration(ttl) * time.Second)}
		if len(customerTokens.m) > 5000 {
			for k, v := range customerTokens.m {
				if v.until.Before(time.Now()) {
					delete(customerTokens.m, k)
				}
			}
		}
		customerTokens.Unlock()
		return tc.api.withToken(token), nil
	}
	if ambiguous {
		return nil, &customerNotIdentified{"More than one customer record matches this person, so their account can't be opened automatically. Offer to connect them with the team."}
	}
	hasTelegram, hasPhone := false, false
	for _, id := range ids {
		hasTelegram = hasTelegram || id.kind == "telegram"
		hasPhone = hasPhone || id.kind == "phone"
	}
	if hasTelegram && !hasPhone {
		return nil, &customerNotIdentified{"This Telegram account isn't linked to a customer yet. Ask the customer to tap the 'Share my phone number' button " +
			"(call request_phone_number if available), or to open the Telegram link the store sent with their invoice. Then try again."}
	}
	return nil, &customerNotIdentified{"No customer account matches this phone number. They may have registered with a different number: offer to connect them with the team."}
}

type customerRun func(ctx context.Context, s *Server, api *apiClient, args map[string]any) *toolResult

func customerTool(run customerRun) nativeFn {
	return func(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
		api, err := customerClient(ctx, tc, str(args["customer_identity"]))
		if err != nil {
			var ni *customerNotIdentified
			if errors.As(err, &ni) {
				return &toolResult{Content: []content{{Type: "text", Text: "CUSTOMER_NOT_IDENTIFIED: " + ni.msg}}, IsError: true}
			}
			return errorResult(err)
		}
		return run(ctx, s, api, args)
	}
}

func customerGet(route string, idArg string, queryKeys ...string) customerRun {
	return func(ctx context.Context, s *Server, api *apiClient, args map[string]any) *toolResult {
		p := route
		if idArg != "" {
			p = strings.Replace(route, ":id", url.PathEscape(str(args[idArg])), 1)
		}
		q := map[string]any{}
		for _, k := range queryKeys {
			q[k] = args[k]
		}
		data, err := api.get(ctx, p, q)
		if err != nil {
			return errorResult(err)
		}
		return s.asResult(data)
	}
}

func customerPDF(route, idArg, fileName string) customerRun {
	return func(ctx context.Context, s *Server, api *apiClient, args map[string]any) *toolResult {
		delivery := takeDelivery(args)
		p := strings.Replace(route, ":id", url.PathEscape(str(args[idArg])), 1)
		f, err := api.download(ctx, http.MethodGet, p, nil, nil)
		if err != nil {
			return errorResult(err)
		}
		name := f.fileName
		if name == "" {
			name = fileName
		}
		return s.deliver(api, delivery, p, name, f, "Downloaded "+name+" ("+itoa(kb(f.bytes))+" KB), attached as a file.")
	}
}

func init() {
	nativeTools["my_account"] = customerTool(customerGet("/api/v1/portal/me", ""))
	nativeTools["my_invoices"] = customerTool(customerGet("/api/v1/portal/invoices", "", "status"))
	nativeTools["my_invoice"] = customerTool(customerGet("/api/v1/portal/invoices/:id", "invoice_id"))
	nativeTools["my_invoice_pdf"] = customerTool(customerPDF("/api/v1/portal/invoices/:id/pdf", "invoice_id", "invoice.pdf"))
	nativeTools["my_payments"] = customerTool(customerGet("/api/v1/portal/payments", ""))
	nativeTools["my_loyalty"] = customerTool(customerGet("/api/v1/portal/loyalty", ""))
	nativeTools["my_statements"] = customerTool(customerGet("/api/v1/portal/statements", ""))
	nativeTools["my_statement_pdf"] = customerTool(customerPDF("/api/v1/portal/statements/:id/pdf", "statement_id", "statement.pdf"))
	nativeTools["my_support_tickets"] = customerTool(customerGet("/api/v1/portal/tickets", ""))
	nativeTools["set_my_promotions"] = customerTool(func(ctx context.Context, s *Server, api *apiClient, args map[string]any) *toolResult {
		receive, ok := args["receive"].(bool)
		if !ok {
			return &toolResult{Content: []content{{Type: "text", Text: "receive (true or false) is required"}}, IsError: true}
		}
		data, err := api.request(ctx, http.MethodPut, "/api/v1/portal/marketing-preference", requestOpts{body: map[string]any{"whatsapp_promotions": receive}})
		if err != nil {
			return errorResult(err)
		}
		return s.asResult(data)
	})
	nativeTools["create_my_support_ticket"] = customerTool(func(ctx context.Context, s *Server, api *apiClient, args map[string]any) *toolResult {
		data, err := api.post(ctx, "/api/v1/portal/tickets", map[string]any{"subject": args["subject"], "description": args["description"]})
		if err != nil {
			return errorResult(err)
		}
		return s.asResult(data)
	})
}
