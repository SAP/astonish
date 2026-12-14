package launcher

import (
	"strings"
	"unicode"
)

// browserReadPredicate is a deliberately small JavaScript expression parser, not
// a JavaScript evaluator. Only DOM observation primitives and expression-bodied
// element predicates are admitted. Unknown syntax retains exact-action approval.
func browserReadPredicate(source string) bool {
	if len(source) > 8192 {
		return false
	}
	p := browserPredicateParser{}
	for i := 0; i < len(source); {
		c := source[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		start := i
		if c == '\'' || c == '"' {
			i++
			for i < len(source) && source[i] != c {
				if source[i] == '\\' {
					i++
					if i >= len(source) {
						return false
					}
				}
				if source[i] == '\n' || source[i] == '\r' {
					return false
				}
				i++
			}
			if i >= len(source) {
				return false
			}
			i++
		} else if unicode.IsLetter(rune(c)) || c == '_' || c >= '0' && c <= '9' {
			i++
			for i < len(source) && (unicode.IsLetter(rune(source[i])) || source[i] == '_' || source[i] >= '0' && source[i] <= '9') {
				i++
			}
		} else {
			matched := false
			for _, op := range []string{"===", "!==", "=>", "&&", "||", ">=", "<=", "==", "!=", "(", ")", ".", "!", ">", "<"} {
				if strings.HasPrefix(source[i:], op) {
					i += len(op)
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		p.tokens = append(p.tokens, source[start:i])
	}
	return len(p.tokens) > 0 && p.expression(0, "") && p.pos == len(p.tokens)
}

type browserPredicateParser struct {
	tokens     []string
	pos, depth int
}

func (p *browserPredicateParser) peek() string {
	if p.pos == len(p.tokens) {
		return ""
	}
	return p.tokens[p.pos]
}
func (p *browserPredicateParser) take(s string) bool {
	if p.peek() != s {
		return false
	}
	p.pos++
	return true
}
func (p *browserPredicateParser) literal() bool {
	s := p.peek()
	if s == "" {
		return false
	}
	if s[0] == '\'' || s[0] == '"' {
		p.pos++
		return true
	}
	if s == "true" || s == "false" || s == "null" {
		p.pos++
		return true
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	p.pos++
	return true
}
func predicatePrecedence(s string) int {
	switch s {
	case "||":
		return 1
	case "&&":
		return 2
	case "===", "!==", "==", "!=":
		return 3
	case ">", "<", ">=", "<=":
		return 4
	}
	return 0
}
func (p *browserPredicateParser) expression(min int, parameter string) bool {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 64 || !p.atom(parameter) {
		return false
	}
	for {
		precedence := predicatePrecedence(p.peek())
		if precedence == 0 || precedence < min {
			return true
		}
		p.pos++
		if !p.expression(precedence+1, parameter) {
			return false
		}
	}
}
func (p *browserPredicateParser) atom(parameter string) bool {
	if p.take("!") {
		return p.atom(parameter)
	}
	if p.take("(") {
		return p.expression(0, parameter) && p.take(")")
	}
	if p.literal() {
		return true
	}
	if parameter != "" {
		if !p.take(parameter) || !p.take(".") {
			return false
		}
		if p.take("innerText") {
			// Admit only the fixed observation chain, not arbitrary string calls,
			// method arguments, computed access, or another property traversal.
			return p.take(".") && p.take("trim") && p.take("(") && p.take(")") && p.take(".") && p.take("length")
		}
		return p.take("complete") || p.take("naturalWidth") || p.take("naturalHeight")
	}
	if p.take("document") {
		if !p.take(".") {
			return false
		}
		if p.take("readyState") {
			return true
		}
		if !p.take("querySelector") || !p.take("(") {
			return false
		}
		s := p.peek()
		return s != "" && (s[0] == '\'' || s[0] == '"') && p.literal() && p.take(")")
	}
	if !p.take("Array") || !p.take(".") || !p.take("from") || !p.take("(") || !p.take("document") || !p.take(".") {
		return false
	}
	if !p.take("images") {
		if !p.take("querySelectorAll") || !p.take("(") {
			return false
		}
		s := p.peek()
		if s == "" || (s[0] != '\'' && s[0] != '"') || !p.literal() || !p.take(")") {
			return false
		}
	}
	if !p.take(")") || !p.take(".") {
		return false
	}
	filter := p.take("filter")
	if !filter && !p.take("some") {
		return false
	}
	if !p.take("(") {
		return false
	}
	param := p.peek()
	// A single local identifier cannot access globals, assign, or execute a
	// statement body. Only image fields and innerText.trim().length are readable.
	if param == "" || param == "document" || param == "Array" {
		return false
	}
	for i, c := range param {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	p.pos++
	if !p.take("=>") || !p.expression(0, param) || !p.take(")") {
		return false
	}
	if filter {
		return p.take(".") && p.take("length")
	}
	return true
}
