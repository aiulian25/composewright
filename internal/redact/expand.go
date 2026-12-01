package redact

import "strings"

const (
	expansionOpen   = "${"
	expansionClose  = '}'
	dollar          = '$'
	optionalColon   = ':'
	expansionEnders = "$}"
	// expansionOperators follow a name, after an optional colon, and start a
	// default (-, =), an alternative (+) or an error message (?).
	expansionOperators = "-=?+"
)

// enclosing is an open ${NAME<operator> whose text is being read: whether
// that text stands in for a secret, and whether it is only an error message.
type enclosing struct {
	standsIn bool
	message  bool
}

// expand reads value once, left to right. It returns value with the default
// and alternative values of its expansions masked where they stand in for a
// secret: every one when secret, else those under a variable whose name
// sounds secret. It also reports whether value is nothing but expansions and
// the punctuation joining them. A bare $NAME counts as an expansion only
// when bare allows it: for a secret it cannot be told from a password that
// starts with a dollar sign. An escaped $$ is literal text.
func (masker *Masker) expand(value string, secret, bare bool) (string, bool) {
	var written strings.Builder
	var open []enclosing
	only, found := true, false
	for index := 0; index < len(value); {
		rest := value[index:]
		inDefault := len(open) > 0
		if name, operator, isExpansion := bracedStart(rest); isExpansion {
			found = true
			written.WriteString(expansionOpen + name + operator)
			index += len(expansionOpen) + len(name) + len(operator)
			if operator == "" {
				written.WriteByte(expansionClose)
				index++
				continue
			}
			inherited := inDefault && open[len(open)-1].standsIn
			open = append(open, enclosing{standsIn: secret || inherited || IsSecretName(name), message: strings.HasSuffix(operator, errorOperator)})
			continue
		}
		if rest[0] == expansionClose && inDefault {
			open = open[:len(open)-1]
			written.WriteByte(expansionClose)
			index++
			continue
		}
		if length := bareLength(rest); length > 0 && bare {
			found = found || !inDefault
			written.WriteString(rest[:length])
			index += length
			continue
		}
		run := literalRun(rest, inDefault)
		index += len(run)
		if !inDefault {
			only = only && strings.TrimFunc(run, isReferenceJoiner) == ""
			written.WriteString(run)
			continue
		}
		innermost := open[len(open)-1]
		if innermost.standsIn && !innermost.message && !IsMask(run) {
			run = masker.mask(run)
		}
		written.WriteString(run)
	}
	return written.String(), only && found && len(open) == 0
}

// bracedStart reads ${NAME} or ${NAME<operator> at the start of text: the
// name, and the operator when a default, alternative or message follows.
func bracedStart(text string) (name, operator string, found bool) {
	if !strings.HasPrefix(text, expansionOpen) {
		return "", "", false
	}
	after := text[len(expansionOpen):]
	length := nameLength(after)
	if length == 0 || length == len(after) {
		return "", "", false
	}
	name, after = after[:length], after[length:]
	if after[0] == expansionClose {
		return name, "", true
	}
	operator = after[:1]
	if after[0] == optionalColon && len(after) > 1 {
		operator = after[:2]
	}
	if !strings.ContainsRune(expansionOperators, rune(operator[len(operator)-1])) {
		return "", "", false
	}
	return name, operator, true
}

// bareLength is the length of a $NAME at the start of text, or 0.
func bareLength(text string) int {
	if len(text) < 2 || text[0] != dollar {
		return 0
	}
	length := nameLength(text[1:])
	if length == 0 {
		return 0
	}
	return length + 1
}

// nameLength is how much of the start of text is a variable name.
func nameLength(text string) int {
	for index := 0; index < len(text); index++ {
		character := text[index]
		letter := character == '_' || (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z')
		digit := character >= '0' && character <= '9'
		if !letter && (!digit || index == 0) {
			return index
		}
	}
	return len(text)
}

// literalRun is the text at the start of text up to the next dollar sign,
// or, inside a default, the next closing brace. It always takes at least one
// character, and an escaped $$ whole, so the scan moves on.
func literalRun(text string, inDefault bool) string {
	enders := string(dollar)
	if inDefault {
		enders = expansionEnders
	}
	start := 1
	if strings.HasPrefix(text, escapedDollar) {
		start = len(escapedDollar)
	}
	for {
		next := strings.IndexAny(text[start:], enders)
		if next < 0 {
			return text
		}
		start += next
		if !strings.HasPrefix(text[start:], escapedDollar) {
			return text[:start]
		}
		start += len(escapedDollar)
	}
}
