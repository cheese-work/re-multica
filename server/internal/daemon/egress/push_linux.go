package egress

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	commandLine     = regexp.MustCompile(`^[0-9a-f]{40} ([0-9a-f]{40}) (refs/heads/[a-zA-Z0-9_./-]+)$`)
	capabilities    = regexp.MustCompile(`^(report-status(-v2)?|side-band-64k|quiet|ofs-delta|atomic|object-format=sha1|agent=[a-zA-Z0-9./_-]+)( (report-status(-v2)?|side-band-64k|quiet|ofs-delta|atomic|object-format=sha1|agent=[a-zA-Z0-9./_-]+))*$`)
	branchComponent = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`)
)

func (p Repo) canWrite(prefix string) bool {
	task := strings.TrimSuffix(strings.TrimPrefix(prefix, "refs/heads/rc-isolated/"), "/")
	return p.WriteVerified && p.DefaultBranch != "" && branchComponent.MatchString(task)
}

func taskRef(ref, prefix, base string) bool {
	branch, ok := strings.CutPrefix(ref, prefix)
	if !ok || ref == "refs/heads/"+base || strings.Contains(branch, "..") || strings.HasSuffix(branch, ".") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if !branchComponent.MatchString(part) || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// Verify every command before minting. Keep the pack unread until it streams.
func checkedPush(body io.Reader, prefix, base string) io.Reader {
	var commands bytes.Buffer
	seen := make(map[string]bool)
	for {
		var header [4]byte
		if _, err := io.ReadFull(body, header[:]); err != nil {
			return nil
		}
		size, err := strconv.ParseUint(string(header[:]), 16, 16)
		if err != nil || commands.Len()+int(size) > 64<<10 || size > 65520 {
			return nil
		}
		commands.Write(header[:])
		if size == 0 && len(seen) > 0 {
			return io.MultiReader(&commands, body)
		}
		if size == 0 { // Git's streaming probe must contain only a flush packet.
			if _, err := io.ReadFull(body, header[:1]); err == io.EOF {
				return &commands
			}
		}
		if size <= 4 {
			return nil
		}
		packet := make([]byte, size-4)
		if _, err := io.ReadFull(body, packet); err != nil {
			return nil
		}
		commands.Write(packet)
		line, caps, found := strings.Cut(strings.TrimSuffix(string(packet), "\n"), "\x00")
		if found != (len(seen) == 0) || (found && !capabilities.MatchString(strings.TrimPrefix(caps, " "))) {
			return nil
		}
		match := commandLine.FindStringSubmatch(line)
		if match == nil || match[1] == strings.Repeat("0", 40) ||
			!taskRef(match[2], prefix, base) || seen[match[2]] {
			return nil
		}
		seen[match[2]] = true
	}
}
