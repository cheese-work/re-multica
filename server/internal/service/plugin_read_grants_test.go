package service

import (
	"context"
	"github.com/jackc/pgx/v5/pgtype"
	"testing"
)

func TestPluginReadGrantBoundary(t *testing.T) {
	s := &PluginService{}
	for _, tc := range []struct {
		name              string
		manifest, granted []string
	}{
		{"unrequested capability", []string{"docs:read"}, []string{"docs:read", "net:example.com"}},
		{"duplicate", []string{"docs:read"}, []string{"docs:read", "docs:read"}},
		{"malformed ID", []string{"docs:read"}, []string{"docs:read", "docs:read:bad"}},
		{"missing base capability", []string{"issues:read"}, []string{"issues:read", "docs:read:11111111-1111-4111-8111-111111111111"}},
		{"partial consent", []string{"docs:read", "issues:read"}, []string{"docs:read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.installationReadScopes(context.Background(), pgtype.UUID{}, pgtype.UUID{}, tc.manifest, tc.granted); err == nil {
				t.Fatal("invalid consent accepted")
			}
		})
	}
	if _, err := s.installationReadScopes(context.Background(), pgtype.UUID{}, pgtype.UUID{}, []string{"issues:read", "docs:read"}, []string{"docs:read", "issues:read"}); err != nil {
		t.Fatal(err)
	}
}
