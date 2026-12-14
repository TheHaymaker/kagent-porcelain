package jira

import (
	"strings"
	"unicode"

	"github.com/thehaymaker/kagent-porcelain/tools/internal/validate"
)

// scopeJQL confines a caller's JQL to the allowed projects:
//
//	project in ("A", "B") AND (<caller's filter>) ORDER BY <caller's order>
//
// The caller's ORDER BY clause has to stay at the end, so it is split off
// first. The filter is parenthesised, and its own parentheses and quotes must
// balance, so nothing in it ("x) OR (project = OTHER") can close our
// parenthesis early and widen the search beyond the allowed projects.
// Results are checked against the allowed projects again after the search.
func scopeJQL(projects []string, jql string) (string, error) {
	filter, order, err := splitOrderBy(jql)
	if err != nil {
		return "", err
	}
	quoted := make([]string, len(projects))
	for i, p := range projects {
		quoted[i] = `"` + p + `"`
	}
	out := "project in (" + strings.Join(quoted, ", ") + ")"
	if f := strings.TrimSpace(filter); f != "" {
		out += " AND (" + f + ")"
	}
	if order != "" {
		out += " ORDER BY " + order
	}
	return out, nil
}

// splitOrderBy returns the filter and the ORDER BY clause (without the
// keywords) of a JQL query, ignoring "order by" inside quoted strings or
// parentheses. It fails if the filter's quotes or parentheses do not balance.
func splitOrderBy(jql string) (filter, order string, err error) {
	inQuote := rune(0)
	escaped := false
	depth := 0
	runes := []rune(jql)
	end := len(runes)
scan:
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case inQuote != 0:
			if r == inQuote {
				inQuote = 0
			}
		case r == '"' || r == '\'':
			inQuote = r
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 {
				return "", "", validate.Errorf("jql", "has a ')' without a matching '('")
			}
		case (r == 'o' || r == 'O') && depth == 0 && (i == 0 || !isWord(runes[i-1])):
			rest := string(runes[i:])
			if n := orderByLen(rest); n > 0 {
				order = strings.TrimSpace(rest[n:])
				end = i
				break scan
			}
		}
	}
	if inQuote != 0 {
		return "", "", validate.Errorf("jql", "has an unterminated quoted string")
	}
	if depth != 0 {
		return "", "", validate.Errorf("jql", "has unbalanced parentheses")
	}
	if strings.ContainsAny(order, "()\"'\\") {
		return "", "", validate.Errorf("jql", "ORDER BY may name fields and ASC/DESC only")
	}
	return string(runes[:end]), order, nil
}

// orderByLen returns the length of a leading "order by" (any case, any
// spacing) followed by a non-word character, or 0.
func orderByLen(s string) int {
	if len(s) < 5 || !strings.EqualFold(s[:5], "order") {
		return 0
	}
	j := 5
	for j < len(s) && unicode.IsSpace(rune(s[j])) {
		j++
	}
	if j == 5 || len(s) < j+2 || !strings.EqualFold(s[j:j+2], "by") {
		return 0
	}
	j += 2
	if j < len(s) && isWord(rune(s[j])) {
		return 0
	}
	return j
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
