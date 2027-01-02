package service

import (
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/multica-ai/multica/server/internal/publiclinks"
	nethtml "golang.org/x/net/html"
)

func emailButton(href, label string) string {
	return fmt.Sprintf(`<a href="%s" style="display:inline-block;margin:8px 0 0;padding:10px 16px;border-radius:6px;background:#18181b;color:#fff;font-weight:600;text-decoration:none;">%s</a>`,
		html.EscapeString(href), html.EscapeString(label))
}

func emailSecurityButton(appURL, label string) string {
	if appURL == "" {
		return ""
	}
	return "<div>" + emailButton(appURL+"/account/security", label) + "</div>"
}

func emailSupportFooter(lang, address string) string {
	if address == "" {
		address = publiclinks.SupportEmail()
	}
	if address != "" {
		href := address
		if !emailHTTPS(href) {
			href = (&url.URL{Scheme: "mailto", Opaque: url.PathEscape(address)}).String()
		}
		address = fmt.Sprintf(`<a href="%s" style="color:inherit;">%s</a>`,
			html.EscapeString(href), html.EscapeString(address))
		switch lang {
		case "zh-Hans":
			return "需要帮助？请联系 " + address + "。"
		case "zh-Hant":
			return "需要協助？請聯絡 " + address + "。"
		default:
			return "Need help? Contact " + address + "."
		}
	}
	switch lang {
	case "zh-Hans":
		return "需要帮助？请联系你的工作区所有者。"
	case "zh-Hant":
		return "需要協助？請聯絡你的工作區擁有者。"
	default:
		return "Need help? Contact the owner of your workspace."
	}
}

// emailPlainText keeps the visible copy and action destinations in order.
func emailPlainText(body string) string {
	_, content, _ := strings.Cut(body, "<table")
	tokens := nethtml.NewTokenizer(strings.NewReader("<table" + content))
	var text strings.Builder
	var href string
	for {
		switch tokens.Next() {
		case nethtml.ErrorToken:
			return strings.TrimSpace(text.String())
		case nethtml.StartTagToken:
			tag := tokens.Token()
			if tag.Data == "a" {
				for _, attr := range tag.Attr {
					if attr.Key == "href" && !strings.HasPrefix(attr.Val, "mailto:") {
						href = attr.Val
					}
				}
			}
			if tag.Data == "br" {
				text.WriteByte('\n')
			}
		case nethtml.EndTagToken:
			switch tokens.Token().Data {
			case "a":
				if href != "" {
					fmt.Fprintf(&text, "\n%s\n", href)
					href = ""
				}
			case "div", "p", "h2", "tr", "li":
				text.WriteByte('\n')
			}
		case nethtml.TextToken:
			if value := string(tokens.Text()); strings.TrimSpace(value) != "" {
				text.WriteString(value)
			}
		}
	}
}

const emailDarkStyle = `<style>
@media (prefers-color-scheme:dark) {
  [style*="background:#f4f4f5"] { background:#19191b!important; }
  [style*="background:#ffffff"] { background:#242427!important; }
  [style*="color:#18181b"] { color:#fafafa!important; }
  [style*="color:#52525b"], [style*="color:#71717a"] { color:#c7c7ce!important; }
  [style*="solid #e4e4e7"] { border-color:#45454d!important; }
  [style*="background:#fef2f2"] { background:#3a2025!important; }
  [style*="solid #fecaca"] { border-color:#764449!important; }
  [style*="color:#b91c1c"] { color:#ffb4b8!important; }
  [style*="background:#18181b"] { background:#e4e4e7!important;color:#18181b!important; }
}
</style>`
