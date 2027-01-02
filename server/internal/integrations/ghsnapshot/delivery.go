package ghsnapshot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/pelletier/go-toml/v2"
)

// Delivery classes say what a merged change still needs before its issue is
// done (RC-308), from the least to the most.
const (
	DeliveryNone     = protocol.PRDeliveryNone     // nothing: done at merge
	DeliveryPipeline = protocol.PRDeliveryPipeline // a deployment: done once deployed
	DeliveryLive     = protocol.PRDeliveryLive     // a deployment, then a check by the step's handler
)

var deliveryRank = map[string]int{DeliveryNone: 0, DeliveryPipeline: 1, DeliveryLive: 2}

// StricterDelivery returns the class that needs more of the two.
func StricterDelivery(a, b string) string {
	if deliveryRank[b] > deliveryRank[a] {
		return b
	}
	return a
}

// deliveryRules is a repository's .multica/delivery.toml: the paths that do not
// need a live check. A pattern ending in "/" covers everything below that
// directory. Any other pattern is a path.Match glob, matched against the file
// name when it has no "/". Unlisted files are live.
type deliveryRules struct {
	None     []string `toml:"none"`
	Pipeline []string `toml:"pipeline"`
}

func parseDeliveryRules(content []byte) (deliveryRules, error) {
	var rules deliveryRules
	// A misspelt key must not silently change what counts as live.
	if err := toml.NewDecoder(bytes.NewReader(content)).DisallowUnknownFields().Decode(&rules); err != nil {
		return rules, err
	}
	for _, pattern := range append(append([]string{}, rules.None...), rules.Pipeline...) {
		if _, err := path.Match(pattern, ""); err != nil {
			return rules, fmt.Errorf("pattern %q: %w", pattern, err)
		}
	}
	return rules, nil
}

func (r deliveryRules) class(file string) string {
	switch {
	// A change cannot relax the rules that classify it.
	case strings.HasPrefix(file, ".multica/"):
		return DeliveryLive
	case matchesAny(r.Pipeline, file):
		return DeliveryPipeline
	case matchesAny(r.None, file):
		return DeliveryNone
	}
	return DeliveryLive
}

func matchesAny(patterns []string, file string) bool {
	for _, pattern := range patterns {
		name := file
		if !strings.Contains(pattern, "/") {
			name = path.Base(file)
		}
		ok, _ := path.Match(pattern, name)
		if ok || (strings.HasSuffix(pattern, "/") && strings.HasPrefix(file, pattern)) {
			return true
		}
	}
	return false
}

// DeliveryClass classifies a pull request's changed files by the rules on the
// repository's default branch. It errors when there are no readable rules.
func (c *Client) DeliveryClass(ctx context.Context, installationID int64, owner, repo string, number int32) (string, error) {
	base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	raw, err := c.restGet(ctx, installationID, base+"/contents/.multica/delivery.toml")
	if err != nil {
		return "", err
	}
	var file struct {
		Content string `json:"content"`
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		return "", errors.New("github REST: unreadable file")
	}
	content, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return "", errors.New("github REST: unreadable file")
	}
	rules, err := parseDeliveryRules(content)
	if err != nil {
		return "", fmt.Errorf("delivery.toml: %w", err)
	}
	class := DeliveryNone
	// Past ten pages the change is too large to call anything but live.
	for page := 1; page <= 10; page++ {
		raw, err = c.restGet(ctx, installationID, fmt.Sprintf("%s/pulls/%d/files?per_page=100&page=%d", base, number, page))
		if err != nil {
			return "", err
		}
		var files []struct {
			Filename string `json:"filename"`
			Previous string `json:"previous_filename"`
		}
		if err = json.Unmarshal(raw, &files); err != nil {
			return "", errors.New("github REST: unreadable file list")
		}
		for _, f := range files {
			class = StricterDelivery(class, rules.class(f.Filename))
			if f.Previous != "" {
				class = StricterDelivery(class, rules.class(f.Previous))
			}
		}
		if len(files) < 100 {
			if page == 1 && len(files) == 0 {
				break
			}
			return class, nil
		}
	}
	return DeliveryLive, nil
}
