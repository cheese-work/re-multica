package testutil

import (
	"os"
	"strings"
)

// DatabaseURL requires explicit opt-in before a database-backed test connects.
// Panic also stops TestMain setup before it can create or delete fixtures.
func DatabaseURL() string {
	dsn := os.Getenv("DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		panic("database tests require an explicit DATABASE_URL pointing to a disposable test database")
	}
	return dsn
}
