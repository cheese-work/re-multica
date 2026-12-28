package main

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Check the URL before pgx fills in default ports. Keep connection parsing
// and validation with pgx after this check.
func hasExplicitMigrationPort(dbURL string) bool {
	scheme, target, ok := strings.Cut(dbURL, "://")
	if !ok || (scheme != "postgres" && scheme != "postgresql") {
		return false
	}

	// Like pgx, look for userinfo before the first slash. A password may
	// contain a question mark, so strip credentials before splitting the query.
	if i := strings.IndexAny(target, "@/"); i >= 0 && target[i] == '@' {
		target = target[i+1:]
	}
	address, query, _ := strings.Cut(target, "?")
	// pgx trims raw spaces in query keys, which net/url would keep.
	if strings.ContainsRune(query, ' ') {
		return false
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	if ports := params["port"]; len(ports) > 0 {
		// The final query value overrides every port in the authority.
		for _, port := range strings.Split(ports[len(ports)-1], ",") {
			if !isMigrationPort(port) {
				return false
			}
		}
		return true
	}

	authority, _, _ := strings.Cut(address, "/")
	for _, host := range strings.Split(authority, ",") {
		_, rawPort, err := net.SplitHostPort(host)
		if err != nil {
			return false
		}
		port, err := url.PathUnescape(rawPort)
		if err != nil || !isMigrationPort(port) {
			return false
		}
	}
	return true
}

func isMigrationPort(port string) bool {
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number != 0
}
