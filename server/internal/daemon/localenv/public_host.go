package localenv

import (
	"net/url"
	"strings"
)

// DefaultHost is the host in environment URLs. It opens only on the machine
// running the environment, unless that machine names a host others can reach.
const DefaultHost = "localhost"

// publicURL points a localhost URL at the public host. Any other host, such as
// 127.0.0.1, is the repository's own choice and stays as declared.
func publicURL(raw, host string) string {
	u, err := url.Parse(raw)
	if host == DefaultHost || err != nil || u.Hostname() != DefaultHost {
		return raw
	}
	u.Host = host + strings.TrimPrefix(u.Host, DefaultHost)
	return u.String()
}
