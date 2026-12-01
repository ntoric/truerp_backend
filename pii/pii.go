// Package pii encrypts identity and bank numbers before they reach the
// database. Declare a model field as pii.String and it is encrypted on every
// write and decrypted on every read.
package pii

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

const (
	// KeyEnv holds the key, OldKeysEnv the comma-separated keys it replaced.
	KeyEnv     = "PII_ENCRYPTION_KEY"
	OldKeysEnv = "PII_ENCRYPTION_OLD_KEYS"
	minKeyLen  = 32

	// Stored values look like enc:v1:<key id>:<base64 of nonce and ciphertext>.
	// Anything else is plaintext from before encryption.
	prefix = "enc:v1:"

	// Used until a key is configured. It is in the source code, so it keeps
	// nothing from anyone holding that; setting a key re-encrypts everything.
	fallbackKey = "truerp-pii-fallback-key-not-secret"
)

// String is text that is only ever stored encrypted. Empty text stays empty.
type String string

type key struct {
	id  string
	gcm cipher.AEAD
}

func newKey(secret string) (key, error) {
	sum := sha256.Sum256([]byte("truerp-pii-v1\x00" + secret))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return key{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return key{}, err
	}
	id := sha256.Sum256(append([]byte("key id\x00"), sum[:]...))
	return key{hex.EncodeToString(id[:4]), gcm}, nil
}

type ring struct {
	current key
	byID    map[string]key
}

func loadRing(current, old string) (*ring, error) {
	current = strings.TrimSpace(current)
	secrets := []string{}
	if current != "" {
		if len(current) < minKeyLen {
			return nil, fmt.Errorf("%s must be at least %d characters; generate one with: openssl rand -base64 32", KeyEnv, minKeyLen)
		}
		secrets = append(secrets, current)
	} else if strings.TrimSpace(old) != "" {
		return nil, fmt.Errorf("%s is set without %s", OldKeysEnv, KeyEnv)
	}
	for _, s := range strings.Split(old, ",") {
		if s = strings.TrimSpace(s); s != "" {
			secrets = append(secrets, s)
		}
	}
	secrets = append(secrets, fallbackKey)
	r := &ring{byID: map[string]key{}}
	for i, s := range secrets {
		k, err := newKey(s)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			r.current = k
		}
		r.byID[k.id] = k
	}
	return r, nil
}

var (
	mu       sync.Mutex
	cached   *ring
	cachedOf [2]string
)

// keys follows the environment; deriving is skipped while it stays the same.
func keys() (*ring, error) {
	env := [2]string{os.Getenv(KeyEnv), os.Getenv(OldKeysEnv)}
	mu.Lock()
	defer mu.Unlock()
	if cached != nil && cachedOf == env {
		return cached, nil
	}
	r, err := loadRing(env[0], env[1])
	if err != nil {
		return nil, err
	}
	cached, cachedOf = r, env
	return r, nil
}

// KeyConfigured reports whether a private key is set.
func KeyConfigured() bool { return strings.TrimSpace(os.Getenv(KeyEnv)) != "" }

// IsEncrypted reports whether a stored value is encrypted.
func IsEncrypted(stored string) bool { return strings.HasPrefix(stored, prefix) }

// Encrypt returns the stored form of text.
func Encrypt(text string) (string, error) {
	if text == "" {
		return "", nil
	}
	r, err := keys()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, r.current.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := r.current.gcm.Seal(nonce, nonce, []byte(text), nil)
	return prefix + r.current.id + ":" + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt reads a stored value. current is false when the value should be
// written again: it is plaintext, or encrypted with a replaced key.
func Decrypt(stored string) (text string, current bool, err error) {
	rest, encrypted := strings.CutPrefix(stored, prefix)
	if !encrypted {
		return stored, stored == "", nil
	}
	r, err := keys()
	if err != nil {
		return "", false, err
	}
	id, body, _ := strings.Cut(rest, ":")
	k, ok := r.byID[id]
	if !ok {
		return "", false, fmt.Errorf("value is encrypted with key %q, which is not in %s or %s", id, KeyEnv, OldKeysEnv)
	}
	sealed, err := base64.RawStdEncoding.DecodeString(body)
	if err != nil || len(sealed) < k.gcm.NonceSize() {
		return "", false, errors.New("encrypted value is damaged")
	}
	n := k.gcm.NonceSize()
	plain, err := k.gcm.Open(nil, sealed[:n], sealed[n:], nil)
	if err != nil {
		return "", false, errors.New("encrypted value is damaged")
	}
	return string(plain), id == r.current.id, nil
}

// Value encrypts on the way into the database.
func (s String) Value() (driver.Value, error) {
	return Encrypt(string(s))
}

// Scan decrypts on the way out. It fails rather than returning something else:
// a blank or garbled number could be saved back over the real one.
func (s *String) Scan(v interface{}) error {
	var stored string
	switch t := v.(type) {
	case nil:
	case string:
		stored = t
	case []byte:
		stored = string(t)
	default:
		return fmt.Errorf("cannot read %T as encrypted text", v)
	}
	text, _, err := Decrypt(stored)
	if err == nil {
		*s = String(text)
	}
	return err
}

// GormDataType keeps the column a plain text column.
func (String) GormDataType() string { return "string" }
