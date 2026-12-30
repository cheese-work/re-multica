package publiclinks

import (
	"net/mail"
	"os"
	"strings"
)

// SupportEmail is the public, instance-wide support contact. Its absence
// tells callers to direct the user to their workspace owner.
func SupportEmail() string {
	value := strings.TrimSpace(os.Getenv("MULTICA_SUPPORT_EMAIL"))
	addr, err := mail.ParseAddress(value)
	if err != nil || addr.Address != value || strings.ContainsAny(value, "\r\n") {
		return ""
	}
	if IsUpstreamHost(value[strings.LastIndex(value, "@")+1:]) {
		return ""
	}
	return value
}

func IsUpstreamHost(host string) bool {
	host = strings.ToLower(strings.TrimRight(host, "."))
	return host == "multica.ai" || strings.HasSuffix(host, ".multica.ai")
}
