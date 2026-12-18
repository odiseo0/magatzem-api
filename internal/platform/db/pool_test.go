package db

import (
	"strings"
	"testing"
)

func TestRedactURLCredentials(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		secret string
		want   string
	}{
		{
			name:   "url userinfo",
			in:     "invalid dsn postgres://magatzem:super-secret@localhost:5432/db",
			secret: "super-secret",
			want:   "postgres://[REDACTED]@localhost:5432/db",
		},
		{
			name:   "libpq unquoted password",
			in:     "host=localhost user=magatzem password=secret_pw_123 dbname=magatzem",
			secret: "secret_pw_123",
			want:   "password=[REDACTED]",
		},
		{
			name:   "libpq quoted password case insensitive",
			in:     "host=localhost PASSWORD='my secret pass' user=magatzem",
			secret: "my secret pass",
			want:   "password=[REDACTED]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactURLCredentials(tc.in)
			if strings.Contains(got, tc.secret) {
				t.Fatalf("secret %q leaked in %q", tc.secret, got)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want substring %q", got, tc.want)
			}
		})
	}
}
