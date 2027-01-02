package featureflags

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"
)

const switchLine = "- **Switch:**"
const excludedLine = "- **Not a switch:**"

var registryLine = regexp.MustCompile("^" + regexp.QuoteMeta(switchLine) + " `([a-zA-Z0-9_-]+)` · (server|workspace|machine) · since ([0-9-]+) · review ([0-9-]+) · issue ((?:RC|MUL)-[1-9][0-9]*) · by (\\S.*?) · why: (\\S.*?) · needs: (\\S.*)$")
var exclusionLine = regexp.MustCompile("^" + regexp.QuoteMeta(excludedLine) + " `([a-zA-Z0-9_-]+)` · (\\S.*)$")

func validateSwitchRegistry(ledger fs.FS, reads map[string]string) ([]Switch, error) {
	files, err := fs.Glob(ledger, "*.md")
	if err != nil {
		return nil, err
	}
	var rows []Switch
	classified := make(map[string]bool)
	var problems []error
	for _, file := range files {
		body, err := fs.ReadFile(ledger, file)
		if err != nil {
			return nil, err
		}
		var fenced bool
		for offset, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "```") {
				fenced = !fenced
			}
			if fenced {
				continue
			}
			var key string
			switch {
			case strings.HasPrefix(line, switchLine):
				row, err := parseSwitchRegistryRow(line)
				if err != nil {
					problems = append(problems, fmt.Errorf("%s:%d: %w", file, offset+1, err))
					continue
				}
				key = row.Key
				rows = append(rows, row)
			case strings.HasPrefix(line, excludedLine):
				match := exclusionLine.FindStringSubmatch(line)
				if match == nil {
					problems = append(problems, fmt.Errorf("%s:%d: expected %s `KEY` · reason", file, offset+1, excludedLine))
					continue
				}
				key = match[1]
			default:
				continue
			}
			if classified[key] {
				problems = append(problems, fmt.Errorf("%s:%d: duplicate switch classification for %s", file, offset+1, key))
			}
			classified[key] = true
			if reads[key] == "" {
				problems = append(problems, fmt.Errorf("%s:%d: %s has no source read", file, offset+1, key))
			}
		}
	}
	for key, location := range reads {
		if !classified[key] {
			problems = append(problems, fmt.Errorf("%s: %s is unclassified; add %s `%s` · <kind> · since YYYY-MM-DD · review YYYY-MM-DD · issue RC-N · by <owner> · why: <reason> · needs: <condition>, or %s `%s` · <reason>", location, key, switchLine, key, excludedLine, key))
		}
	}
	slices.SortFunc(rows, func(a, b Switch) int { return strings.Compare(a.Key, b.Key) })
	slices.SortFunc(problems, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return rows, errors.Join(problems...)
}

func parseSwitchRegistryRow(line string) (Switch, error) {
	match := registryLine.FindStringSubmatch(line)
	if match == nil {
		return Switch{}, errors.New("malformed switch line")
	}
	for _, date := range match[3:5] {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return Switch{}, fmt.Errorf("invalid date %q", date)
		}
	}
	if match[4] < match[3] {
		return Switch{}, errors.New("review date precedes since date")
	}
	return Switch{Key: match[1], Kind: match[2], Since: match[3], ReviewOn: match[4], Issue: match[5], By: match[6], Why: match[7], Needs: match[8]}, nil
}
