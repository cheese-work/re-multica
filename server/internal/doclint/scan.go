package doclint

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/cases"
)

var (
	titlePrefix = regexp.MustCompile(`^(\p{Nd}+[.)][\s\p{Z}\v\x{85}]|\[|[A-Z]{2,5}-\p{Nd}+)`)
	heading     = regexp.MustCompile(`^[\s\p{Z}\v\x{85}]*#[\s\p{Z}\v\x{85}]+([^\n]+)`)
	docLink     = regexp.MustCompile(`(?:mention://doc/|/docs/)([0-9a-f-]{36})`)
	ownerLine   = regexp.MustCompile(`(?i)phụ trách`)
	checkDate   = regexp.MustCompile(`(?i)(đã (kiểm|đối chiếu)|checked|verified)[^\n]{0,80}\p{Nd}{1,4}[-/]\p{Nd}{1,2}`)
	oldRoot     = regexp.MustCompile(`^[67]\.[\s\p{Z}\v\x{85}]*`)
)

func BadTitle(title string) bool {
	return badTitle(title, title)
}

func badTitle(title, prefix string) bool {
	return !strings.HasPrefix(title, "Standing Approvals") &&
		(utf8.RuneCountInString(title) > 60 || titlePrefix.MatchString(prefix))
}

type Document struct {
	ID, Title, FolderID, Content string
}

type Folder struct {
	Title, ParentID string
}

type finding struct {
	level, rule string
	docs        map[string]string
}

type Result []finding

// Scan expects a snapshot containing only workspace-visible documents and folders.
func Scan(docs []Document, folders map[string]Folder, exemptRoots []string) (Result, error) {
	linked := make(map[string]bool)
	for _, doc := range docs {
		for _, match := range docLink.FindAllStringSubmatch(doc.Content, -1) {
			if match[1] != doc.ID {
				linked[match[1]] = true
			}
		}
	}

	result := Result{
		{"BLOCK", "title", map[string]string{}},
		{"BLOCK", "outside a folder", map[string]string{}},
		{"WARN", "repeats its title", map[string]string{}},
		{"WARN", "no owner line", map[string]string{}},
		{"WARN", "no check date", map[string]string{}},
		{"WARN", "nothing links to it", map[string]string{}},
	}
	fold := cases.Fold()
	for _, doc := range docs {
		root, err := rootTitle(doc.FolderID, folders)
		if err != nil {
			return nil, err
		}
		match := heading.FindStringSubmatch(doc.Content)
		repeated := match != nil && fold.String(strings.TrimSpace(match[1])) == fold.String(strings.TrimSpace(doc.Title))
		fails := [...]bool{
			badTitle(doc.Title, strings.TrimLeftFunc(doc.Title, unicode.IsSpace)),
			doc.FolderID == "",
			repeated,
			!ownerLine.MatchString(doc.Content),
			!checkDate.MatchString(doc.Content),
			!linked[doc.ID] && (doc.FolderID == "" || !slices.Contains(exemptRoots, oldRoot.ReplaceAllString(root, ""))),
		}
		for i, failed := range fails {
			if failed {
				result[i].docs[doc.ID] = doc.Title
			}
		}
	}
	return result, nil
}

func rootTitle(id string, folders map[string]Folder) (string, error) {
	for depth := 0; id != ""; depth++ {
		folder, ok := folders[id]
		if !ok || depth >= len(folders) {
			return "", fmt.Errorf("workspace docs folder tree is incomplete or cyclic")
		}
		if folder.ParentID == "" {
			return folder.Title, nil
		}
		id = folder.ParentID
	}
	return "", nil
}

func (r Result) Counts() map[string]int {
	counts := make(map[string]int, len(r))
	for _, f := range r {
		counts[f.rule] = len(f.docs)
	}
	return counts
}

func (r Result) Report() string {
	var message strings.Builder
	message.WriteString("Docs lint\n\n")
	if r == nil {
		message.WriteString("Không đọc đủ dữ liệu.")
	}
	for i, f := range r {
		if i > 0 {
			message.WriteByte('\n')
		}
		fmt.Fprintf(&message, "- %s · %s · %d", f.level, f.rule, len(f.docs))
	}
	return message.String()
}

// Digest preserves the retired Python reporter's json.dumps(sort_keys=True)
// format so a deployment can reuse the existing observation.
func (r Result) Digest() string {
	if r == nil {
		return fmt.Sprintf("%x", sha256.Sum256([]byte("null")))
	}
	var canonical strings.Builder
	canonical.WriteByte('[')
	for i, f := range r {
		if i > 0 {
			canonical.WriteString(", ")
		}
		fmt.Fprintf(&canonical, `[%q, %q, {`, f.level, f.rule)
		for j, id := range slices.Sorted(maps.Keys(f.docs)) {
			if j > 0 {
				canonical.WriteString(", ")
			}
			quoteASCII(&canonical, id)
			canonical.WriteString(": ")
			quoteASCII(&canonical, f.docs[id])
		}
		canonical.WriteString("}]")
	}
	canonical.WriteByte(']')
	return fmt.Sprintf("%x", sha256.Sum256([]byte(canonical.String())))
}

func quoteASCII(out *strings.Builder, value string) {
	var quoted bytes.Buffer
	encoder := json.NewEncoder(&quoted)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value) // A string encoded into a buffer cannot fail.
	for _, char := range strings.TrimSuffix(quoted.String(), "\n") {
		switch {
		case char < 0x7f:
			out.WriteRune(char)
		case char <= 0xffff:
			fmt.Fprintf(out, `\u%04x`, char)
		default:
			hi, lo := utf16.EncodeRune(char)
			fmt.Fprintf(out, `\u%04x\u%04x`, hi, lo)
		}
	}
}
