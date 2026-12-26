package utils

import (
	"context"
	"log"
	"net/url"
	"os"
	"strings"
	"time"
	"truerp/telemetry"

	"github.com/redis/go-redis/v9"
)

// Redis is the optional shared cache. It is nil unless REDIS_URL is set and
// reachable at startup; every caller must treat nil (and any Redis error) as
// "no cache" and fall back to the database, so Redis is never required.
var Redis *redis.Client

// redisOpTimeout bounds each cache round trip: a slow or unreachable Redis
// must cost a request a few milliseconds at most, never stall it.
const redisOpTimeout = 150 * time.Millisecond

// InitRedis connects to REDIS_URL (e.g. redis://:password@redis:6379/0) when
// it is set. Failure is logged and leaves the cache disabled.
func InitRedis() {
	raw := strings.TrimSpace(os.Getenv("REDIS_URL"))
	if raw == "" {
		log.Println("[redis] REDIS_URL not set; shared cache disabled")
		return
	}
	opts, err := redis.ParseURL(raw)
	if err != nil {
		// Parse errors can quote the whole URL, password included.
		log.Printf("[redis] invalid REDIS_URL, shared cache disabled: %s", redactURLSecret(err.Error(), raw))
		return
	}
	opts.DialTimeout = 2 * time.Second
	opts.ReadTimeout = redisOpTimeout
	opts.WriteTimeout = redisOpTimeout
	opts.MaxRetries = 1
	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		log.Printf("[redis] %s unreachable, shared cache disabled: %v", opts.Addr, err)
		_ = client.Close()
		return
	}
	telemetry.InstrumentRedis(client)
	Redis = client
	setCatalogVersionStore(redisVersionStore{client})
	log.Printf("[redis] connected to %s", opts.Addr)
}

// redactURLSecret removes the credentials of rawURL from msg.
func redactURLSecret(msg, rawURL string) string {
	msg = strings.ReplaceAll(msg, rawURL, "<REDIS_URL>")
	if u, err := url.Parse(rawURL); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			msg = strings.ReplaceAll(msg, pw, "***")
		}
	}
	// A URL too malformed to parse may still carry "user:password@".
	start := strings.Index(rawURL, "//") + 2
	if at := strings.LastIndex(rawURL, "@"); start >= 2 && at > start {
		msg = strings.ReplaceAll(msg, rawURL[start:at], "***")
	}
	return msg
}
