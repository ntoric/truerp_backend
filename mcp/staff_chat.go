package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Staff chat mode — owners, managers and staff use TruERP from WhatsApp or
// Telegram through an agent platform such as Goosebot.
//
// The agent connects with an OAuth client whose only scope is "staff_chat" and
// sends the chat's channel-verified identity in the X-Chat-Identity header on
// every request. A staff member links their chat once with a one-time code
// from their logged-in account (Chat access); afterwards each request is
// exchanged for a 15-minute token for that user (POST /api/v1/oauth/staff-token),
// so every tool runs with the staff member's own role, store and permissions.
// An unlinked chat can only use the tools in this file.

const chatIdentityHeader = "X-Chat-Identity"

const notLinkedMessage = "STAFF_NOT_LINKED: this chat isn't linked to a TruERP account yet. Ask the user to open TruERP → Profile → Chat access, " +
	"create a link code and send it here (e.g. \"link ABCD-EFGH\"); then call link_my_chat with that code."

const chatDisabledMessage = "CHAT_ACCESS_DISABLED: chat access is turned off for this store. Linking again won't help; " +
	"ask the user to contact their administrator or use the TruERP app."

const noIdentityMessage = "STAFF_NOT_IDENTIFIED: this channel didn't provide a verified identity, so TruERP can't be used from here. " +
	"Use WhatsApp or Telegram, or the TruERP app."

func itoa(n int) string { return strconv.Itoa(n) }

// chatContext is a staff chat connection's agent token and identity.
type chatContext struct {
	mu         sync.Mutex
	agentToken string
	identity   string
}

func (c *chatContext) get() (string, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentToken, c.identity
}

func (c *chatContext) setAgentToken(t string) {
	c.mu.Lock()
	c.agentToken = t
	c.mu.Unlock()
}

type staffUser struct {
	ID   any    `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type staffSession struct {
	token   string
	until   time.Time
	storeID string
	user    staffUser
	access  string
	// disabled: linked, but the store turned chat access off (no token).
	disabled bool
}

var staffCache = struct {
	sync.Mutex
	session map[string]*staffSession
	until   map[string]time.Time
}{session: map[string]*staffSession{}, until: map[string]time.Time{}}

func identityBody(raw string) map[string]any {
	body := map[string]any{}
	for _, id := range parseIdentity(raw) {
		if id.kind == "telegram" && body["telegram_user_id"] == nil {
			body["telegram_user_id"] = id.value
		}
		if id.kind == "phone" && body["phone"] == nil {
			body["phone"] = id.value
		}
	}
	if len(body) == 0 {
		return nil
	}
	return body
}

func forgetStaff(agentToken, identity string) {
	k := hashKey(agentToken, identity)
	staffCache.Lock()
	delete(staffCache.session, k)
	delete(staffCache.until, k)
	staffCache.Unlock()
}

// postAgent calls a staff chat endpoint with the agent's own token.
func (s *Server) postAgent(ctx context.Context, api *apiClient, path, agentToken string, body any) (int, map[string]any, error) {
	res, err := api.dispatch(ctx, http.MethodPost, path, requestOpts{body: body, bearer: agentToken, noStore: true, timeout: 15 * time.Second})
	if err != nil {
		return 0, nil, err
	}
	m := decodeObject(jsonOrNil(res.body))
	if m == nil {
		m = map[string]any{}
	}
	return res.status, m, nil
}

func jsonOrNil(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return rawJSON(b)
}

// resolveStaff returns the staff member linked to this chat, or nil when the
// chat isn't linked (or has no verified identity).
func (s *Server) resolveStaff(ctx context.Context, api *apiClient, agentToken, identity string) (*staffSession, error) {
	body := identityBody(identity)
	if body == nil {
		return nil, nil
	}
	k := hashKey(agentToken, identity)
	staffCache.Lock()
	if staffCache.until[k].After(time.Now()) {
		sess := staffCache.session[k]
		staffCache.Unlock()
		return sess, nil
	}
	staffCache.Unlock()

	status, r, err := s.postAgent(ctx, api, "/api/v1/oauth/staff-token", agentToken, body)
	if err != nil {
		return nil, err
	}
	var sess *staffSession
	if status == http.StatusOK && str(r["access_token"]) != "" {
		ttl := 900.0
		if v, ok := toFloat(r["expires_in"]); ok {
			ttl = v
		}
		if ttl-60 > 60 {
			ttl -= 60
		} else {
			ttl = 60
		}
		sess = &staffSession{
			token:  str(r["access_token"]),
			until:  time.Now().Add(time.Duration(ttl) * time.Second),
			access: str(r["access"]),
		}
		if r["store_id"] != nil {
			sess.storeID = str(r["store_id"])
		}
		if u, ok := r["user"].(map[string]any); ok {
			sess.user = staffUser{ID: u["id"], Name: str(u["name"]), Role: str(u["role"])}
		}
	} else if str(r["error"]) == "chat_access_disabled" {
		sess = &staffSession{disabled: true}
	} else if status != http.StatusNotFound && status != http.StatusForbidden {
		msg := str(r["error_description"])
		if msg == "" {
			msg = str(r["error"])
		}
		if msg == "" {
			msg = "unknown error"
		}
		return nil, fmt.Errorf("TruERP refused the staff chat agent (%d): %s", status, msg)
	}
	// Negative answers are re-checked after 10 s, so a fresh link works quickly.
	until := time.Now().Add(10 * time.Second)
	if sess != nil && !sess.disabled {
		until = sess.until
	}
	staffCache.Lock()
	staffCache.session[k] = sess
	staffCache.until[k] = until
	if len(staffCache.until) > 10000 {
		for kk, u := range staffCache.until {
			if u.Before(time.Now()) {
				delete(staffCache.until, kk)
				delete(staffCache.session, kk)
			}
		}
	}
	staffCache.Unlock()
	return sess, nil
}

func needChat(tc *toolContext) (agentToken, identity string, err error) {
	if tc.chat == nil {
		return "", "", errors.New("This tool only works on a staff chat connection (an OAuth client with the staff_chat scope).")
	}
	agentToken, identity = tc.chat.get()
	if identityBody(identity) == nil {
		return "", "", errors.New(noIdentityMessage)
	}
	return agentToken, identity, nil
}

func errorText(r map[string]any, fallback string) string {
	if m := str(r["error_description"]); m != "" {
		return m
	}
	if m := str(r["error"]); m != "" {
		return m
	}
	return fallback
}

func init() {
	nativeTools["link_my_chat"] = func(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
		agentToken, ident, err := needChat(tc)
		if err != nil {
			return errorResult(err)
		}
		body := identityBody(ident)
		body["code"] = args["code"]
		status, r, err := s.postAgent(ctx, tc.api, "/api/v1/oauth/staff-link", agentToken, body)
		if err != nil {
			return errorResult(err)
		}
		if status != http.StatusOK {
			return errorResult(errors.New(errorText(r, fmt.Sprintf("link failed (%d)", status))))
		}
		forgetStaff(agentToken, ident)
		user, _ := r["user"].(map[string]any)
		access := str(r["access"])
		label := map[string]string{"read": "view only", "write": "view and make changes", "admin": "full admin"}[access]
		if label == "" {
			label = access
		}
		return s.asResult(struct {
			Linked  bool   `json:"linked"`
			User    any    `json:"user"`
			Access  any    `json:"access"`
			Message string `json:"message"`
		}{true, r["user"], r["access"], fmt.Sprintf("This chat is now linked to %s (%s) with %s access. All TruERP tools now act as that user.", str(user["name"]), str(user["role"]), label)})
	}

	nativeTools["unlink_my_chat"] = func(ctx context.Context, s *Server, tc *toolContext, _ map[string]any) *toolResult {
		agentToken, ident, err := needChat(tc)
		if err != nil {
			return errorResult(err)
		}
		status, r, err := s.postAgent(ctx, tc.api, "/api/v1/oauth/staff-unlink", agentToken, identityBody(ident))
		if err != nil {
			return errorResult(err)
		}
		if status != http.StatusOK {
			return errorResult(errors.New(errorText(r, fmt.Sprintf("unlink failed (%d)", status))))
		}
		forgetStaff(agentToken, ident)
		unlinked := truthyJS(r["unlinked"])
		msg := "This chat wasn't linked."
		if unlinked {
			msg = "This chat is no longer linked to TruERP."
		}
		return s.asResult(struct {
			Unlinked bool   `json:"unlinked"`
			Message  string `json:"message"`
		}{unlinked, msg})
	}

	nativeTools["my_chat_access"] = func(ctx context.Context, s *Server, tc *toolContext, _ map[string]any) *toolResult {
		agentToken, ident, err := needChat(tc)
		if err != nil {
			return errorResult(err)
		}
		sess, err := s.resolveStaff(ctx, tc.api, agentToken, ident)
		if err != nil {
			return errorResult(err)
		}
		if sess == nil {
			return s.asResult(struct {
				Linked  bool   `json:"linked"`
				Message string `json:"message"`
			}{false, notLinkedMessage})
		}
		if sess.disabled {
			return s.asResult(struct {
				Linked  bool   `json:"linked"`
				Enabled bool   `json:"enabled"`
				Message string `json:"message"`
			}{true, false, chatDisabledMessage})
		}
		return s.asResult(struct {
			Linked  bool      `json:"linked"`
			User    staffUser `json:"user"`
			Access  string    `json:"access"`
			StoreID string    `json:"store_id,omitempty"`
		}{true, sess.user, sess.access, sess.storeID})
	}
}
