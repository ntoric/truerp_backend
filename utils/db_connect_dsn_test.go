package utils

import "testing"

func TestSQLiteDSN(t *testing.T) {
	cases := map[string]string{
		"/data/truerp.db":                     "/data/truerp.db?_journal_mode=WAL&_busy_timeout=15000&_txlock=immediate",
		"file:/data/truerp.db?cache=shared":   "file:/data/truerp.db?cache=shared&_journal_mode=WAL&_busy_timeout=15000&_txlock=immediate",
		"/data/truerp.db?_busy_timeout=30000": "/data/truerp.db?_busy_timeout=30000&_journal_mode=WAL&_txlock=immediate",
	}
	for in, want := range cases {
		if got := sqliteDSN(in); got != want {
			t.Errorf("sqliteDSN(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigureSessionTokenTTL(t *testing.T) {
	prev := sessionTokenTTL
	t.Cleanup(func() { sessionTokenTTL = prev })

	t.Setenv("SESSION_TOKEN_TTL", "")
	ConfigureSessionTokenTTL(720 * 3600e9)
	if SessionTokenTTL().Hours() != 720 {
		t.Fatalf("default not applied: %s", SessionTokenTTL())
	}
	t.Setenv("SESSION_TOKEN_TTL", "48h")
	ConfigureSessionTokenTTL(24 * 3600e9)
	if SessionTokenTTL().Hours() != 48 {
		t.Fatalf("env not applied: %s", SessionTokenTTL())
	}
	t.Setenv("SESSION_TOKEN_TTL", "bogus")
	ConfigureSessionTokenTTL(24 * 3600e9)
	if SessionTokenTTL().Hours() != 24 {
		t.Fatalf("invalid env should fall back: %s", SessionTokenTTL())
	}
}
