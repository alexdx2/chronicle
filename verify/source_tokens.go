package verify

import (
	"bytes"
	"regexp"
	"strings"
)

var sourceSyntax = regexp.MustCompile(endpointSyntax.String() + `|[\w$.]+|===|==|=>|[^\s]`)
var sourceIdentifier = regexp.MustCompile(`^[a-zA-Z_$][\w$]*$`)

type sourceToken struct {
	text  string
	line  int
	index int // position in the token list
	start int // byte offset in the tokenized content
}

func tokenizeSource(content []byte) []sourceToken {
	var tokens []sourceToken
	line, offset := 1, 0
	for _, span := range sourceSyntax.FindAllIndex(content, -1) {
		line += bytes.Count(content[offset:span[0]], []byte{'\n'})
		tokens = append(tokens, sourceToken{text: string(content[span[0]:span[1]]), line: line, index: len(tokens), start: span[0]})
		offset = span[0]
	}
	return tokens
}

// sourceArguments splits an argument list, object or array and returns the
// index of its closing delimiter.
func sourceArguments(tokens []sourceToken) ([][]sourceToken, int) {
	var args [][]sourceToken
	depth, start := 1, 1
	for i, token := range tokens[1:] {
		j := i + 1
		switch token.text {
		case "(", "{", "[":
			depth++
		case ")", "}", "]":
			depth--
			if depth == 0 {
				if start < j {
					args = append(args, tokens[start:j])
				}
				return args, j
			}
		case ",":
			if depth == 1 {
				if start < j {
					args = append(args, tokens[start:j])
				}
				start = j + 1
			}
		}
	}
	return nil, 0
}

// sourceFunctionBody returns the body of a function or arrow whose parameter
// list starts the tokens. A TypeScript return type, a block body and an
// expression body are all read.
func sourceFunctionBody(tokens []sourceToken) []sourceToken {
	if len(tokens) == 0 {
		return nil
	}
	var rest []sourceToken
	switch {
	case tokens[0].text == "(":
		_, end := sourceArguments(tokens)
		if end == 0 {
			return nil
		}
		rest = tokens[end+1:]
	case len(tokens) > 1 && sourceIdentifier.MatchString(tokens[0].text) && tokens[1].text == "=>":
		rest = tokens[1:]
	default:
		return nil
	}
	if len(rest) > 0 && rest[0].text == ":" {
		j := 1
		for j < len(rest) && j < 40 && rest[j].text != "{" && rest[j].text != "=>" && rest[j].text != ";" {
			j++
		}
		if j >= len(rest) || rest[j].text == ";" {
			return nil
		}
		rest = rest[j:]
	}
	if len(rest) == 0 {
		return nil
	}
	if rest[0].text == "=>" {
		rest = rest[1:]
		if len(rest) == 0 {
			return nil
		}
		if rest[0].text != "{" {
			return sourceExpression(rest)
		}
	}
	if rest[0].text != "{" {
		return nil
	}
	_, end := sourceArguments(rest)
	if end == 0 {
		return nil
	}
	return rest[1:end]
}

// sourceExpression returns the tokens of one expression: up to a separator, a
// closing delimiter or a new statement on a later line.
func sourceExpression(tokens []sourceToken) []sourceToken {
	depth := 0
	for i, token := range tokens {
		switch token.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth == 0 {
				return tokens[:i]
			}
			depth--
		case ";", ",":
			if depth == 0 {
				return tokens[:i]
			}
		}
		if depth == 0 && i > 0 && token.line > tokens[i-1].line && !continuesExpression(tokens[i-1].text, token.text) {
			return tokens[:i]
		}
	}
	return tokens
}

func continuesExpression(prev, next string) bool {
	const operators = ".+-*/%&|^<>=?:!,"
	return strings.ContainsRune(operators, rune(prev[len(prev)-1])) || strings.ContainsRune(operators+")]}", rune(next[0]))
}

// sourceCallableBody reads the body of a function expression, an arrow or an
// async variant of either.
func sourceCallableBody(tokens []sourceToken) []sourceToken {
	if len(tokens) > 0 && tokens[0].text == "async" {
		tokens = tokens[1:]
	}
	if len(tokens) > 1 && tokens[0].text == "function" {
		tokens = tokens[1:]
		if sourceIdentifier.MatchString(tokens[0].text) {
			tokens = tokens[1:]
		}
	}
	return sourceFunctionBody(tokens)
}

// sourceBindingValue returns the tokens after `=` of `const name = ...`,
// `const name: Type = ...` (also let and var), or nil.
func sourceBindingValue(tokens []sourceToken, i int) []sourceToken {
	if i+2 >= len(tokens) || !sourceIdentifier.MatchString(tokens[i+1].text) {
		return nil
	}
	switch tokens[i].text {
	case "const", "let", "var":
	default:
		return nil
	}
	j := i + 2
	if tokens[j].text == ":" {
		for j < len(tokens) && j < i+14 && tokens[j].text != "=" && tokens[j].text != ";" {
			j++
		}
	}
	if j+1 >= len(tokens) || tokens[j].text != "=" {
		return nil
	}
	return tokens[j+1:]
}

// enclosingCall returns the index of the `(` of the innermost call that holds
// the token, or false when the token stands outside any call (a block body, a
// statement of its own). Object literals and arrays do not end the search.
func enclosingCall(tokens []sourceToken, at int) (int, bool) {
	parens, braces, brackets := 0, 0, 0
	for k := at - 1; k >= 0; k-- {
		switch tokens[k].text {
		case ")":
			parens++
		case "(":
			if parens == 0 {
				return k, true
			}
			parens--
		case "}":
			braces++
		case "{":
			if braces > 0 {
				braces--
				continue
			}
			if k == 0 || !objectBrace(tokens[k-1].text) {
				return 0, false
			}
		case "]":
			brackets++
		case "[":
			if brackets > 0 {
				brackets--
			}
		case ";":
			if parens == 0 && braces == 0 {
				return 0, false
			}
		}
	}
	return 0, false
}

func objectBrace(prev string) bool {
	switch prev {
	case "(", ",", ":", "=", "[", "return", "?", "||", "&&", "??":
		return true
	}
	return false
}

func sourceLiteral(text string) (string, bool) {
	if len(text) >= 2 && (text[0] == '\'' || text[0] == '"' || text[0] == '`') {
		return text[1 : len(text)-1], true
	}
	return "", false
}
