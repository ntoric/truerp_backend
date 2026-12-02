package pii

import (
	"strings"
	"testing"
)

const keyA, keyB = "key-a-0123456789-0123456789-0123456789", "key-b-0123456789-0123456789-0123456789"

func TestRoundTripAndRotation(t *testing.T) {
	stored := map[string]string{}
	for _, k := range []string{"", keyA, keyB} {
		t.Setenv(KeyEnv, k)
		enc, err := Encrypt("999988887777")
		if err != nil || strings.Contains(enc, "9999") {
			t.Fatal(enc, err)
		}
		again, _ := Encrypt("999988887777")
		if again == enc {
			t.Error("equal values encrypt equally")
		}
		if got, current, err := Decrypt(enc); got != "999988887777" || !current || err != nil {
			t.Fatal(got, current, err)
		}
		stored[k] = enc
	}
	if _, _, err := Decrypt(stored[keyA]); err == nil {
		t.Error("readable with the wrong key")
	}
	t.Setenv(OldKeysEnv, keyA)
	for _, k := range []string{"", keyA} {
		if got, current, err := Decrypt(stored[k]); got != "999988887777" || current || err != nil {
			t.Errorf("old key: %q %v %v", got, current, err)
		}
	}
}

func TestEdges(t *testing.T) {
	t.Setenv(KeyEnv, keyA)
	if enc, _ := Encrypt(""); enc != "" {
		t.Error("empty text is stored as something")
	}
	if got, current, err := Decrypt("ABCDE1234F"); got != "ABCDE1234F" || current || err != nil {
		t.Error("plaintext from before:", got, current, err)
	}
	enc, _ := Encrypt("enc:v1:zz:typed by a user")
	if got, _, err := Decrypt(enc); err != nil || got != "enc:v1:zz:typed by a user" {
		t.Error(got, err)
	}
	enc, _ = Encrypt("secret")
	s := String("unchanged")
	if err := s.Scan(enc[:len(enc)-4] + "AAAA"); err == nil || s != "unchanged" {
		t.Error("tampered value accepted:", s)
	}
	if err := s.Scan(nil); err != nil || s != "" {
		t.Error(s, err)
	}
	t.Setenv(KeyEnv, "short")
	if _, err := Encrypt("x"); err == nil {
		t.Error("short key accepted")
	}
}
