package utils

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Catalog versions let GET /products answer "304 Not Modified" without
// touching the database: each store's catalog (product rows + stock) has a
// version token in Redis that changes on every write to products or
// inventory_stocks, and the response ETag is derived from it.
//
// Tokens are random rather than counters, so a Redis restart or flush can
// never re-issue a token a client already holds; a missing token simply gets
// a fresh one, and clients download the catalog again.
//
// Without Redis this is all inert and /products falls back to an ETag hashed
// from the response body (always correct, saves bandwidth but not work).

const (
	catalogVersionKeyPrefix = "catalog:v:"
	catalogVersionEpochKey  = "catalog:v:epoch"
	catalogVersionTTL       = 30 * 24 * time.Hour
	// CatalogVersionMaxAge bounds how long a version-based ETag stays valid
	// even if no write is ever seen. Invalidation happens in DB callbacks,
	// which can run before a long transaction commits (and a failed Redis
	// write can be lost on shutdown); this caps the staleness those cases
	// could cause. Stock is still re-checked by the API when an invoice is
	// saved.
	CatalogVersionMaxAge = 10 * time.Minute
)

// catalogTables are the tables GET /products reads.
var catalogTables = map[string]bool{"products": true, "inventory_stocks": true}

type versionStore interface {
	// Get returns the tokens for keys, creating any that are missing.
	Get(ctx context.Context, keys []string) ([]string, error)
	// Bump replaces the token of key.
	Bump(ctx context.Context, key string) error
}

var (
	versionStoreMu sync.RWMutex
	versions       versionStore
)

func setCatalogVersionStore(s versionStore) {
	versionStoreMu.Lock()
	versions = s
	versionStoreMu.Unlock()
}

func catalogVersionStore() versionStore {
	versionStoreMu.RLock()
	defer versionStoreMu.RUnlock()
	return versions
}

func newVersionToken() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func catalogUserKey(userID uuid.UUID) string { return catalogVersionKeyPrefix + userID.String() }

// CatalogVersion returns a token identifying the current state of userID's
// catalog, or ok=false when no shared cache is available (or it is degraded)
// and the caller must compute its response.
func CatalogVersion(ctx context.Context, userID uuid.UUID) (string, bool) {
	store := catalogVersionStore()
	if store == nil || pendingBumps.any() {
		// While this instance owes Redis an invalidation, its tokens can't be
		// trusted.
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	tokens, err := store.Get(ctx, []string{catalogVersionEpochKey, catalogUserKey(userID)})
	if err != nil || len(tokens) != 2 {
		return "", false
	}
	bucket := time.Now().Unix() / int64(CatalogVersionMaxAge/time.Second)
	return tokens[0] + "." + tokens[1] + "." + strconv.FormatInt(bucket, 36), true
}

// BumpCatalogVersion invalidates userID's catalog, or every store's catalog
// when userID is nil (writes whose store can't be determined).
func BumpCatalogVersion(userID *uuid.UUID) {
	if catalogVersionStore() == nil {
		return
	}
	key := catalogVersionEpochKey
	if userID != nil && *userID != uuid.Nil {
		key = catalogUserKey(*userID)
	}
	bumpCatalogKey(key)
	// The write may still be inside a transaction: a reader that sees the new
	// token before the commit would tie it to old data. Bump again once
	// typical transactions have committed.
	scheduleRebump(key)
}

func bumpCatalogKey(key string) {
	store := catalogVersionStore()
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	if err := store.Bump(ctx, key); err != nil {
		log.Printf("[redis] catalog invalidation of %s failed, will retry: %v", key, err)
		pendingBumps.add(key)
	}
}

var rebumpDelays = []time.Duration{2 * time.Second, 15 * time.Second}

var rebumps = struct {
	sync.Mutex
	scheduled map[string]bool
}{scheduled: map[string]bool{}}

func scheduleRebump(key string) {
	rebumps.Lock()
	if rebumps.scheduled[key] {
		rebumps.Unlock()
		return
	}
	rebumps.scheduled[key] = true
	rebumps.Unlock()
	go func() {
		var elapsed time.Duration
		for i, d := range rebumpDelays {
			time.Sleep(d - elapsed)
			elapsed = d
			if i == len(rebumpDelays)-1 {
				// Writes landing from here on schedule their own rebumps.
				rebumps.Lock()
				delete(rebumps.scheduled, key)
				rebumps.Unlock()
			}
			bumpCatalogKey(key)
		}
	}()
}

// pendingBumps holds invalidations Redis refused; they are retried until they
// land, and CatalogVersion stays off meanwhile.
var pendingBumps = &pendingSet{keys: map[string]bool{}}

type pendingSet struct {
	sync.Mutex
	keys     map[string]bool
	retrying bool
}

func (p *pendingSet) any() bool {
	p.Lock()
	defer p.Unlock()
	return len(p.keys) > 0
}

func (p *pendingSet) add(key string) {
	p.Lock()
	p.keys[key] = true
	start := !p.retrying
	p.retrying = true
	p.Unlock()
	if start {
		go p.retry()
	}
}

func (p *pendingSet) retry() {
	for {
		time.Sleep(2 * time.Second)
		p.Lock()
		keys := make([]string, 0, len(p.keys))
		for k := range p.keys {
			keys = append(keys, k)
		}
		p.Unlock()
		store := catalogVersionStore()
		for _, k := range keys {
			if store == nil {
				break
			}
			ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
			err := store.Bump(ctx, k)
			cancel()
			if err == nil {
				p.Lock()
				delete(p.keys, k)
				p.Unlock()
			}
		}
		p.Lock()
		if len(p.keys) == 0 {
			p.retrying = false
			p.Unlock()
			return
		}
		p.Unlock()
	}
}

// ── Redis implementation ────────────────────────────────────────────────

type redisVersionStore struct{ c *redis.Client }

func (s redisVersionStore) Get(ctx context.Context, keys []string) ([]string, error) {
	vals, err := s.c.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(keys))
	for i, v := range vals {
		if str, ok := v.(string); ok && str != "" {
			out[i] = str
			continue
		}
		// First use (or evicted): create a token; if another instance won
		// the race, use theirs.
		token := newVersionToken()
		set, err := s.c.SetNX(ctx, keys[i], token, catalogVersionTTL).Result()
		if err != nil {
			return nil, err
		}
		if !set {
			if token, err = s.c.Get(ctx, keys[i]).Result(); err != nil {
				return nil, err
			}
		}
		out[i] = token
	}
	return out, nil
}

func (s redisVersionStore) Bump(ctx context.Context, key string) error {
	return s.c.Set(ctx, key, newVersionToken(), catalogVersionTTL).Err()
}

// ── Invalidation hooks ──────────────────────────────────────────────────

// RegisterCatalogVersionHooks invalidates catalog versions on every GORM
// create/update/delete of a catalog table, and on raw statements that write
// one. Install it once on the shared DB; it does nothing until Redis is up.
func RegisterCatalogVersionHooks(db *gorm.DB) {
	cb := db.Callback()
	_ = cb.Create().After("gorm:create").Register("catalog:invalidate_create", catalogInvalidate)
	_ = cb.Update().After("gorm:update").Register("catalog:invalidate_update", catalogInvalidate)
	_ = cb.Delete().After("gorm:delete").Register("catalog:invalidate_delete", catalogInvalidate)
	_ = cb.Raw().After("gorm:raw").Register("catalog:invalidate_raw", catalogInvalidateRaw)
}

func catalogInvalidate(db *gorm.DB) {
	stmt := db.Statement
	if stmt == nil || db.Error != nil || !catalogTables[stmt.Table] || catalogVersionStore() == nil {
		return
	}
	ids := catalogStatementUserIDs(stmt)
	if len(ids) == 0 {
		BumpCatalogVersion(nil)
		return
	}
	for _, id := range ids {
		id := id
		BumpCatalogVersion(&id)
	}
}

var rawCatalogWrite = regexp.MustCompile(`(?is)^\s*(insert\s+into|update|delete\s+from|truncate(\s+table)?|alter\s+table|merge\s+into)\s+("?\w+"?\.)?"?(products|inventory_stocks)"?\b`)

func catalogInvalidateRaw(db *gorm.DB) {
	if db.Error != nil || db.Statement == nil || catalogVersionStore() == nil {
		return
	}
	if rawCatalogWrite.MatchString(db.Statement.SQL.String()) {
		BumpCatalogVersion(nil)
	}
}

// catalogStatementUserIDs finds the stores a statement wrote to: from the
// rows it carries (creates, saves of loaded models) or, failing that, from a
// "user_id = ?" condition. Empty means unknown.
func catalogStatementUserIDs(stmt *gorm.Statement) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	addID := func(id uuid.UUID) {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	var collect func(v reflect.Value)
	collect = func(v reflect.Value) {
		for v.IsValid() && (v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface) {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		switch v.Kind() {
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				collect(v.Index(i))
			}
		case reflect.Struct:
			if f := v.FieldByName("UserID"); f.IsValid() && f.CanInterface() {
				switch id := f.Interface().(type) {
				case uuid.UUID:
					addID(id)
				case *uuid.UUID:
					if id != nil {
						addID(*id)
					}
				}
			}
		}
	}
	if stmt.ReflectValue.IsValid() {
		collect(stmt.ReflectValue)
	}
	if len(out) > 0 {
		return out
	}
	if c, ok := stmt.Clauses["WHERE"]; ok {
		if where, ok := c.Expression.(clause.Where); ok {
			collectWhereUserIDs(where.Exprs, addID)
		}
	}
	return out
}

func collectWhereUserIDs(exprs []clause.Expression, add func(uuid.UUID)) {
	for _, e := range exprs {
		switch x := e.(type) {
		case clause.Eq:
			if col, ok := x.Column.(clause.Column); ok && col.Name == "user_id" {
				if id := uuidFromValue(x.Value); id != nil {
					add(*id)
				}
			} else if s, ok := x.Column.(string); ok && s == "user_id" {
				if id := uuidFromValue(x.Value); id != nil {
					add(*id)
				}
			}
		case clause.Expr:
			// Only the leading placeholder is unambiguous: "user_id = ? AND id = ?".
			sql := strings.ToLower(strings.TrimSpace(x.SQL))
			sql = strings.TrimPrefix(sql, "(")
			if (strings.HasPrefix(sql, "user_id = ?") || strings.HasPrefix(sql, "user_id=?")) && len(x.Vars) > 0 {
				if id := uuidFromValue(x.Vars[0]); id != nil {
					add(*id)
				}
			}
		case clause.AndConditions:
			collectWhereUserIDs(x.Exprs, add)
		}
	}
}

func uuidFromValue(v interface{}) *uuid.UUID {
	switch t := v.(type) {
	case uuid.UUID:
		if t != uuid.Nil {
			return &t
		}
	case *uuid.UUID:
		if t != nil && *t != uuid.Nil {
			return t
		}
	case string:
		if id, err := uuid.Parse(t); err == nil {
			return &id
		}
	}
	return nil
}

// ── In-memory implementation (tests) ────────────────────────────────────

type memoryVersionStore struct {
	mu     sync.Mutex
	tokens map[string]string
}

func (s *memoryVersionStore) Get(_ context.Context, keys []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(keys))
	for i, k := range keys {
		if s.tokens[k] == "" {
			s.tokens[k] = newVersionToken()
		}
		out[i] = s.tokens[k]
	}
	return out, nil
}

func (s *memoryVersionStore) Bump(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[key] = newVersionToken()
	return nil
}

// UseInMemoryCatalogVersions stands in for Redis in tests: it is per process,
// so it must never back a real deployment (replicas would disagree). The
// returned function restores the previous store.
func UseInMemoryCatalogVersions() (restore func()) {
	prev := catalogVersionStore()
	setCatalogVersionStore(&memoryVersionStore{tokens: map[string]string{}})
	return func() { setCatalogVersionStore(prev) }
}
