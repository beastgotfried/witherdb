// Package privacy masks personal data in diagnostic text, not executable inputs.
package privacy

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"regexp"
	"strings"
)

// PathID must match the UTF-8 digest in migration 15. A common mask would alias worktrees.
func PathID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "path:" + hex.EncodeToString(sum[:])
}

var (
	home          = regexp.MustCompile(`(?i)(^|file://|[\s"'(=,:<>])(?:[a-z]:)?[/\\]+(?:users|home)[/\\]+([^/\\\s:;,"'<>]+(?:[ \t]+[^/\\\s:;,"'<>]+)*)([/\\"']|$)`)
	homeOnly      = regexp.MustCompile(`(?i)(^|file://|[\s"'(=,:<>])(?:[a-z]:)?[/\\]+(?:users|home)[/\\]+[^/\\\s:;,"'<>]+`)
	email         = regexp.MustCompile(`(?i)[\pL\pN.!#$%&*+?^_{}|~-]+(?:'[\pL\pN.!#$%&*+?^_{}|~-]+)*@[\pL\pN_-]+(?:\.[\pL\pN_-]+)+`)
	ipv6          = regexp.MustCompile(`(?i)(?:\b[0-9a-f]{1,4}:|::)[0-9a-f:.]+(?:%[a-z0-9_.-]+)?`)
	ipv4          = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	ssn           = regexp.MustCompile(`\b[0-9]{3}[- ][0-9]{2}[- ][0-9]{4}\b`)
	international = regexp.MustCompile(`\+[1-9](?:[ .()-]*[0-9]){7,14}\b`)
	card          = regexp.MustCompile(`\b[0-9](?:[ -]?[0-9]){12,18}\b`)
	phone         = regexp.MustCompile(`(?:\b1[ .-]?)?(?:\([0-9]{3}\)|\b[0-9]{3})[ .-]?[0-9]{3}[ .-]?[0-9]{4}\b`)
)

// Labels avoid guessing whether a bare word is a person's name or a code symbol.
var fields = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{field(`(?:full|first|middle|last|customer|user|patient|given|family)[ _-]?name|surname`, `[^,;\r\n"<>]+`), `${1}[NAME]`},
	{regexp.MustCompile(`(?i)(^|[{"',;\n][ \t]*)(name["']?[ \t]*[:=][ \t]*"?)[^,;\r\n"<>]+`), `${1}${2}[NAME]`},
	{field(`(?:street|postal|home|billing|shipping|mailing)[ _-]?address|address`, `[^;\r\n"<>]+`), `${1}[ADDRESS]`},
	{field(`dob|date[ _-]?of[ _-]?birth|birth[ _-]?date`, `[^,;\r\n"<>]+`), `${1}[DOB]`},
	{field(`passport(?:[ _-]?(?:no|number))?|national[ _-]?id|tax[ _-]?id|ssn|social[ _-]?security[ _-]?number|driver'?s?[ _-]?licen[cs]e`, `[^,;\r\n"<>]+`), `${1}[ID]`},
	{field(`phone(?:[ _-]?number)?|mobile|telephone`, `[^,;\r\n"<>]+`), `${1}[PHONE]`},
}

func field(label, value string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(\b(?:` + label + `)["']?[ \t]*[:=][ \t]*"?)` + value)
}

func maskIP(match string) string {
	candidate := strings.TrimRight(match, ".")
	if _, err := netip.ParseAddr(candidate); err != nil {
		return match
	}
	return "[IP]" + match[len(candidate):]
}

// Mask keeps category labels stable across retries without retaining a lookup table.
func Mask(s string) string {
	if strings.ContainsAny(s, `/\`) {
		s = home.ReplaceAllString(s, `${1}[HOME]${3}`)
		s = homeOnly.ReplaceAllString(s, `${1}[HOME]`)
	}
	if strings.ContainsAny(s, ":=") {
		for _, f := range fields {
			s = f.pattern.ReplaceAllString(s, f.replacement)
		}
	}
	if strings.Contains(s, "@") {
		s = email.ReplaceAllString(s, "[EMAIL]")
	}
	if strings.Count(s, ":") >= 2 {
		s = ipv6.ReplaceAllStringFunc(s, maskIP)
	}
	if strings.Count(s, ".") >= 3 {
		s = ipv4.ReplaceAllStringFunc(s, maskIP)
	}
	if len(s) >= 8 && strings.ContainsAny(s, "0123456789") {
		s = international.ReplaceAllString(s, "[PHONE]")
		s = card.ReplaceAllString(s, "[CARD]")
		s = ssn.ReplaceAllString(s, "[SSN]")
		s = phone.ReplaceAllString(s, "[PHONE]")
	}
	return s
}
