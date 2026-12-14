package llm

import (
	"encoding/json"
	"regexp"
	"strings"
)

// RepairLLMJSON applies conservative cleanup to malformed LLM JSON output.
// It only returns true when the repaired candidate is syntactically valid JSON.
func RepairLLMJSON(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}

	candidates := []string{raw}
	if cleaned := cleanMarkdownJSONFence(raw); cleaned != raw {
		candidates = append(candidates, cleaned)
	}
	if firstObj, ok := extractFirstJSONObjectFromArray(raw); ok {
		candidates = append(candidates, firstObj)
	}
	if extracted, ok := extractJSONObject(raw); ok {
		candidates = append(candidates, extracted)
	}
	// Bare ranges and table row citations are not JSON string literals (Shared#30).
	if quoted, ok := quoteBareSpanTokens(raw); ok {
		candidates = append(candidates, quoted)
	}
	// Span arrays with unbalanced quotes, e.g. [492,"493,"494,505], are not
	// JSON either; rebuild them from their numeric tokens.
	if rebuilt, ok := rebuildBrokenNumericArrays(raw); ok {
		candidates = append(candidates, rebuilt)
		// The same answer can also contain fully bare row labels. Both
		// repairs must reach the complete response together (ChenWeb#87).
		if quoted, ok := quoteBareSpanTokens(rebuilt); ok {
			candidates = append(candidates, quoted)
		}
	}
	// A single citation can retain its closing bracket but lose its opening
	// bracket. Limit this repair to known citation fields (ChenWeb#97).
	if fixed := missingSpanArrayOpen.ReplaceAllString(raw, `${1}[${2}]${3}`); fixed != raw {
		candidates = append(candidates, fixed)
	}

	// A citation array can be closed before its remaining line numbers.
	// Rejoin only known span fields with wholly valid span tokens (ChenWeb#72).
	if joined := prematureSpanArrayClose.ReplaceAllStringFunc(raw, func(match string) string {
		parts := prematureSpanArrayClose.FindStringSubmatch(match)
		tokens := parts[2] + parts[3]
		for _, token := range strings.Split(tokens, ",") {
			if !numericSpanToken.MatchString(strings.Trim(strings.TrimSpace(token), "\"")) {
				return match
			}
		}
		return parts[1] + tokens + "]"
	}); joined != raw {
		candidates = append(candidates, joined)
	}

	// A model can switch mid-response to backslash-escaping JSON syntax quotes
	// (e.g. [10],\"o\":\"d\"). Unescape only from the first structural \" (ChenWeb#87).
	if unescaped, ok := unescapeStructuralQuotes(raw); ok {
		candidates = append(candidates, unescaped)
	}

	// Every candidate is tried as-is before any is given the string
	// repair. That repair escapes stray quotes, so on a broken span array whose
	// quotes happen to pair up it returns valid JSON holding a corrupted span
	// ("3474,\"3475"), which would win over the correct rebuilt candidate.
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" && json.Valid([]byte(candidate)) {
			return candidate, true
		}
	}
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if repaired, ok := repairJSONStringSyntax(candidate); ok && json.Valid([]byte(repaired)) {
			return repaired, true
		}
	}

	return "", false
}

// malformedProperty matches an identifier followed by a colon, with or
// without the original closing quote. Check it only outside strings.
var malformedProperty = regexp.MustCompile(`^([ \t\r\n]*)([A-Za-z_][A-Za-z0-9_]*)("?[ \t\r\n]*:)`)

func unescapeStructuralQuotes(s string) (string, bool) {
	inString := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inString {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if c == '\\' && i+1 < len(s) && s[i+1] == '"' {
			return s[:i] + strings.ReplaceAll(s[i:], `\"`, `"`), true
		}
	}
	return s, false
}

// singleQuoteCloser matches what follows a ' that closes a value: an optional
// , } or ] and then the end of the line.
var singleQuoteCloser = regexp.MustCompile(`^[,}\]]?[ \t]*\r?\n`)

func repairJSONStringSyntax(s string) (string, bool) {
	if strings.TrimSpace(s) == "" {
		return "", false
	}

	var b strings.Builder
	b.Grow(len(s) + 8)
	inString := false
	escaped := false
	changed := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			continue
		}
		if inString {
			switch c {
			case '\\':
				// Preserve literal commands such as \prime by escaping the
				// backslash before a letter that JSON cannot escape (ChenWeb#50).
				if i+1 < len(s) {
					next := s[i+1]
					isLetter := ('a' <= next && next <= 'z') || ('A' <= next && next <= 'Z')
					if isLetter && !strings.ContainsRune("bfnrtu", rune(next)) {
						b.WriteByte('\\')
						changed = true
					}
				}
				b.WriteByte(c)
				escaped = true
				continue
			case '"':
				// A closed value followed by key": lost both the comma and
				// opening key quote. Repair before inner-object salvage (ChenWeb#64).
				if property := malformedProperty.FindStringSubmatch(s[i+1:]); property != nil && strings.HasPrefix(strings.TrimSpace(property[3]), `"`) {
					b.WriteString(`","`)
					b.WriteString(property[1] + property[2] + property[3])
					i += len(property[0])
					inString = false
					changed = true
					continue
				}
				if looksLikeStringTerminator(s, i+1) {
					b.WriteByte(c)
					inString = false
					continue
				}
				b.WriteByte('\\')
				b.WriteByte('"')
				changed = true
				continue
			case '\'':
				// A value closed with ' leaves a raw line break inside the
				// string, which valid JSON never has (ChenWeb#147).
				if singleQuoteCloser.MatchString(s[i+1:]) {
					b.WriteByte('"')
					inString = false
					changed = true
					continue
				}
			}
			b.WriteByte(c)
			continue
		}

		if c == '"' {
			inString = true
		}
		b.WriteByte(c)
		if c == '{' || c == ',' {
			if property := malformedProperty.FindStringSubmatch(s[i+1:]); property != nil {
				b.WriteString(property[1])
				b.WriteByte('"')
				b.WriteString(property[2])
				b.WriteByte('"')
				b.WriteString(strings.TrimPrefix(property[3], `"`))
				i += len(property[0])
				changed = true
			}
		}
	}

	if inString {
		return "", false
	}
	if !changed {
		return "", false
	}
	return b.String(), true
}

func looksLikeStringTerminator(s string, idx int) bool {
	for idx < len(s) {
		switch s[idx] {
		case ' ', '\n', '\r', '\t':
			idx++
			continue
		case ',', '}', ']', ':':
			return true
		default:
			return false
		}
	}
	return true
}

// numericArrayBody matches a flat array whose body holds only digits, commas,
// hyphens, whitespace, quote characters and the '#', 'h', 'r' of table
// header/row refs. Arrays containing any other character (text values,
// nesting) never match.
var numericArrayBody = regexp.MustCompile(`\[([0-9,"\-\s#hr]*"[0-9,"\-\s#hr]*)\]`)

// numericSpanToken is a line number, an inclusive range N-M, or a table
// header/row ref N#hK / N#rK.
var numericSpanToken = regexp.MustCompile(`^\d+(?:-\d+|#[hr]\d+)?$`)

// rebuildBrokenNumericArrays repairs line-span arrays the model emitted with
// unbalanced quotes (`[492,"493,"494,"495,"496","497,505]`,
// `[151,"153,"158#r1","158#r2"]`, `[330#r1","330#r2"]`). Only arrays that are
// not already valid JSON are touched. Quotes are discarded, then each token is
// re-emitted: plain integers bare, `N-M` ranges and `N#rK` / `N#hK` refs as
// strings. If any token is not a span, that array is left alone. Returns false
// when nothing changed.
func rebuildBrokenNumericArrays(s string) (string, bool) {
	changed := false
	out := numericArrayBody.ReplaceAllStringFunc(s, func(arr string) string {
		if json.Valid([]byte(arr)) {
			return arr
		}
		body := strings.ReplaceAll(arr[1:len(arr)-1], `"`, "")
		var parts []string
		for _, tok := range strings.Split(body, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if !numericSpanToken.MatchString(tok) {
				return arr
			}
			if strings.ContainsAny(tok, "-#") {
				tok = `"` + tok + `"`
			}
			parts = append(parts, tok)
		}
		if len(parts) == 0 {
			return arr
		}
		changed = true
		return "[" + strings.Join(parts, ",") + "]"
	})
	return out, changed
}

// bareSpanToken matches an unquoted line range or table row citation in an array.
var bareSpanToken = regexp.MustCompile(`([\[,]\s*)(\d+(?:-\d+|#[hr]\d+))(\s*[\],])`)

// quoteBareSpanTokens repeats until stable because adjacent tokens share a separator.
func quoteBareSpanTokens(s string) (string, bool) {
	out := s
	for {
		next := bareSpanToken.ReplaceAllString(out, `$1"$2"$3`)
		if next == out {
			break
		}
		out = next
	}
	return out, out != s
}

// A property followed by bare numeric/range/row tokens cannot be valid JSON;
// unlike a generic bracket repair, this does not reinterpret nested value arrays.
var prematureSpanArrayClose = regexp.MustCompile(`("(?:s|l|source_line_spans|evidence_lines)"\s*:\s*\[)([^\[\]{}]*)\]((?:\s*,\s*(?:[0-9]+|"[0-9]+(?:-[0-9]+|#[hr][0-9]+)?"))+)(?:\s*)\]`)

var missingSpanArrayOpen = regexp.MustCompile(`("(?:s|l|source_line_spans|evidence_lines)"\s*:\s*)([1-9][0-9]*)\](\s*,\s*"[A-Za-z_][A-Za-z0-9_]*"\s*:)`)
