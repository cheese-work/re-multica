package agentquestion

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

const (
	UIComparisonHeader  = "X-Multica-UI-Comparison"
	UIComparisonVersion = "1"
)

type UISurface struct {
	Route string `json:"route"`
	Role  string `json:"role"`
	Width int    `json:"width"`
}

type CurrentPage struct {
	UISurface
	Commit     string   `json:"commit"`
	Screenshot string   `json:"screenshot"`
	Controls   []string `json:"controls"`
}

type UIComparison struct {
	UISurface
	DraftScreenshot string       `json:"draft_screenshot"`
	CurrentPage     *CurrentPage `json:"current_page,omitempty"`
	NewPage         bool         `json:"new_page,omitempty"`
	AddsControl     bool         `json:"adds_control,omitempty"`
}

var (
	imageName        = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,120}[.]png$`)
	mainCommit       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	controlPlacement = Question{
		ID:         "control_placement",
		Title:      "Bạn muốn bố trí chức năng mới thế nào?",
		AllowOther: new(bool),
		Options: []Option{
			{ID: "merge", Label: "Gộp thành một chức năng"},
			{ID: "group", Label: "Đặt chung một nhóm"},
			{ID: "keep_both", Label: "Giữ riêng cả hai"},
		},
	}
)

func (c *UIComparison) Validate() error {
	if c == nil {
		return errors.New("ui_comparison: add it to the question JSON and attach the current-page and draft PNGs with --attachment, or set ui_comparison.new_page to true and attach the draft PNG")
	}
	route, err := url.ParseRequestURI(c.Route)
	if err != nil || !strings.HasPrefix(c.Route, "/") || strings.HasPrefix(c.Route, "//") ||
		route.IsAbs() || len(c.Route) > 512 || strings.ContainsAny(c.Route, "\r\n\t <>") {
		return errors.New("ui_comparison.route: give a workspace-relative route starting with /")
	}
	switch c.Role {
	case "owner", "admin", "member", "guest":
	default:
		return errors.New("ui_comparison.role: give the workspace role shown in the draft")
	}
	if c.Width < 1 || c.Width > 4096 || !imageName.MatchString(c.DraftScreenshot) {
		return errors.New("ui_comparison: give the draft viewport width and its PNG attachment filename")
	}
	page := c.CurrentPage
	if c.NewPage {
		if page != nil {
			return errors.New("ui_comparison: new_page cannot include a current page")
		}
		return nil
	}
	if page == nil || page.UISurface != c.UISurface || !mainCommit.MatchString(page.Commit) ||
		!imageName.MatchString(page.Screenshot) || page.Screenshot == c.DraftScreenshot || page.Controls == nil ||
		len(page.Controls) > 100 {
		return errors.New("ui_comparison.current_page: attach the capture from main with matching route, role and width, commit and controls")
	}
	for _, control := range page.Controls {
		if err := checkText("ui_comparison.current_page.controls", strings.TrimSpace(control), 1, MaxTitleRunes); err != nil {
			return err
		}
	}
	return nil
}

func (c UIComparison) EvidenceText(currentURL, draftURL string) string {
	draft := "![Bản nháp](<" + draftURL + ">)"
	if c.NewPage {
		return "**Trang mới**\n\n" + draft
	}
	controls := make([]string, len(c.CurrentPage.Controls))
	for i, control := range c.CurrentPage.Controls {
		controls[i] = escapeInline(control)
	}
	text := "**Trang hiện tại** · `" + c.CurrentPage.Commit + "`"
	if len(controls) > 0 {
		text += "\n\nCác chức năng hiện có · " + strings.Join(controls, ", ")
	}
	return text + "\n\n![Trang hiện tại](<" + currentURL + ">)\n\n**Bản nháp**\n\n" + draft
}
