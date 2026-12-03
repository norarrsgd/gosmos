package query

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

var reserved = map[string]bool{"AND": true, "AS": true, "ASC": true, "BETWEEN": true, "BY": true, "DESC": true, "DISTINCT": true, "FROM": true, "GROUP": true, "IN": true, "JOIN": true, "NOT": true, "OR": true, "ORDER": true, "RANK": true, "SELECT": true, "TOP": true, "WHERE": true}

// ValidateIdentifier checks a source property path before bracket formatting.
func ValidateIdentifier(id string) error {
	if strings.TrimFunc(id, func(r rune) bool { return r == '.' || unicode.IsSpace(r) }) == "" {
		return fmt.Errorf("identifier must contain a property name")
	}
	if utf8.RuneCountInString(id) > 255 || !utf8.ValidString(id) {
		return fmt.Errorf("invalid identifier length or encoding")
	}
	if strings.ContainsAny(id, ";\"]") {
		return fmt.Errorf("identifier contains an SQL delimiter")
	}
	if strings.Contains(id, "--") || strings.Contains(id, "/*") || strings.Contains(id, "*/") {
		return fmt.Errorf("identifier contains an SQL comment")
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return fmt.Errorf("identifier contains a control character")
		}
	}
	return nil
}
func validateAlias(alias string) error {
	if len(alias) == 0 || len(alias) > 128 || reserved[strings.ToUpper(alias)] {
		return fmt.Errorf("invalid SQL alias %q", alias)
	}
	for i, r := range alias {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '_' || i > 0 && r >= '0' && r <= '9') {
			return fmt.Errorf("invalid SQL alias %q", alias)
		}
	}
	return nil
}
func jsonString(s string) string {
	var b strings.Builder
	writeJSONString(&b, s)
	return b.String()
}

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 32 || r > 126 || strings.ContainsRune("\"'&+<>`", r) {
				for _, unit := range utf16.Encode([]rune{r}) {
					fmt.Fprintf(b, `\u%04X`, unit)
				}
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// FormatProperty validates and bracket-formats a source path without a naming policy.
func FormatProperty(alias, path string) (string, error) { return formatProperty(alias, path, nil) }

// PropertySegments returns the validated stored path used by the SQL builder.
func PropertySegments(path string, policy func(string) string) ([]string, error) {
	if err := ValidateIdentifier(path); err != nil {
		return nil, err
	}
	var segments []string
	for part := range strings.SplitSeq(path, ".") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		if policy != nil {
			part = policy(part)
		}
		if err := ValidateIdentifier(part); err != nil {
			return nil, fmt.Errorf("naming policy: %w", err)
		}
		segments = append(segments, part)
	}
	return segments, nil
}

func formatProperty(alias, path string, policy func(string) string) (string, error) {
	if alias == "" {
		alias = "c"
	}
	if e := validateAlias(alias); e != nil {
		return "", e
	}
	segments, err := PropertySegments(path, policy)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(len(alias) + len(path) + 4*len(segments))
	b.WriteString(alias)
	for _, part := range segments {
		b.WriteByte('[')
		writeJSONString(&b, part)
		b.WriteByte(']')
	}
	return b.String(), nil
}
func aliasBase(path string, policy func(string) string) string {
	var parts []string
	for _, p := range strings.Split(path, ".") {
		p = strings.TrimSpace(p)
		if p != "" {
			if policy != nil {
				p = policy(p)
			}
			parts = append(parts, p)
		}
	}
	var b strings.Builder
	underscore := false
	for _, r := range strings.Join(parts, "_") {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			r = '_'
		}
		if r == '_' && underscore {
			continue
		}
		b.WriteRune(r)
		underscore = r == '_'
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		s = "value"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "_" + s
	}
	if reserved[strings.ToUpper(s)] {
		s += "_alias"
	}
	return s
}
