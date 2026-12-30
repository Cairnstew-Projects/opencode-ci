package network

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseManifest parses the TOML subset repo-connect.toml uses: top-level
// `org = "..."`, `[[topics]]` tables with `name = "..."` and (multi-line)
// `subscribers = ["...", ...]`. Every other value — inline tables, deeply
// nested schemas, numbers, booleans — is skipped with balanced-delimiter
// scanning so the manifest can grow without breaking the parser.
func ParseManifest(src string) (*Manifest, error) {
	p := &tomlScanner{src: []byte(src)}
	m := &Manifest{}
	section := ""
	var cur *Topic
	for {
		p.skipSpaceAndComments()
		if p.eof() {
			break
		}
		if p.peek() == '[' {
			if p.peekAt(1) == '[' {
				name, err := p.readTableHeader("[[", "]]")
				if err != nil {
					return nil, err
				}
				section = name
				if name == "topics" {
					m.Topics = append(m.Topics, Topic{})
					cur = &m.Topics[len(m.Topics)-1]
				} else {
					cur = nil
				}
				continue
			}
			name, err := p.readTableHeader("[", "]")
			if err != nil {
				return nil, err
			}
			section = name
			cur = nil
			continue
		}
		key, err := p.readKey()
		if err != nil {
			return nil, err
		}
		p.skipInlineSpace()
		if p.eof() || p.peek() != '=' {
			return nil, p.errorf("expected '=' after key %q", key)
		}
		p.i++
		p.skipInlineSpace()
		switch {
		case section == "" && key == "org":
			s, err := p.readString()
			if err != nil {
				return nil, err
			}
			m.Org = s
		case section == "topics" && cur != nil && key == "name":
			s, err := p.readString()
			if err != nil {
				return nil, err
			}
			cur.Name = s
		case section == "topics" && cur != nil && key == "subscribers":
			list, err := p.readStringArray()
			if err != nil {
				return nil, err
			}
			cur.Subscribers = append(cur.Subscribers, list...)
		default:
			if err := p.skipValue(); err != nil {
				return nil, err
			}
		}
		p.skipInlineSpace()
		if !p.eof() && p.peek() != '\n' && p.peek() != '\r' && p.peek() != '#' {
			return nil, p.errorf("unexpected trailing input after %q", key)
		}
	}
	if strings.TrimSpace(m.Org) == "" {
		return nil, fmt.Errorf("network: manifest has no org")
	}
	return m, nil
}

type tomlScanner struct {
	src []byte
	i   int
}

func (p *tomlScanner) eof() bool  { return p.i >= len(p.src) }
func (p *tomlScanner) peek() byte { return p.src[p.i] }
func (p *tomlScanner) peekAt(n int) byte {
	if p.i+n >= len(p.src) {
		return 0
	}
	return p.src[p.i+n]
}

func (p *tomlScanner) errorf(format string, args ...any) error {
	line := 1 + strings.Count(string(p.src[:p.i]), "\n")
	return fmt.Errorf("network: manifest line %d: %s", line, fmt.Sprintf(format, args...))
}

func (p *tomlScanner) skipInlineSpace() {
	for !p.eof() && (p.src[p.i] == ' ' || p.src[p.i] == '\t') {
		p.i++
	}
}

// skipSpaceAndComments skips whitespace, newlines and # comments between
// statements.
func (p *tomlScanner) skipSpaceAndComments() {
	for !p.eof() {
		switch p.src[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
		case '#':
			for !p.eof() && p.src[p.i] != '\n' {
				p.i++
			}
		default:
			return
		}
	}
}

func (p *tomlScanner) readTableHeader(open, close string) (string, error) {
	p.i += len(open)
	start := p.i
	for !p.eof() && p.peek() != ']' {
		if p.peek() == '\n' {
			return "", p.errorf("unterminated table header")
		}
		p.i++
	}
	if p.eof() || !strings.HasPrefix(string(p.src[p.i:]), close) {
		return "", p.errorf("unterminated table header")
	}
	name := strings.TrimSpace(string(p.src[start:p.i]))
	p.i += len(close)
	if name == "" {
		return "", p.errorf("empty table header")
	}
	return name, nil
}

func (p *tomlScanner) readKey() (string, error) {
	p.skipInlineSpace()
	if p.eof() {
		return "", p.errorf("unexpected end of input")
	}
	if p.peek() == '"' {
		return p.readString()
	}
	if p.peek() == '\'' {
		return p.readLiteralString()
	}
	start := p.i
	for !p.eof() {
		c := p.peek()
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			p.i++
			continue
		}
		break
	}
	if p.i == start {
		return "", p.errorf("expected key")
	}
	return string(p.src[start:p.i]), nil
}

func (p *tomlScanner) readString() (string, error) {
	if p.eof() || p.peek() != '"' {
		return "", p.errorf("expected string")
	}
	if strings.HasPrefix(string(p.src[p.i:]), `"""`) {
		p.i += 3
		if strings.HasPrefix(string(p.src[p.i:]), "\n") {
			p.i++
		}
		var b strings.Builder
		for !p.eof() {
			if strings.HasPrefix(string(p.src[p.i:]), `"""`) {
				p.i += 3
				return b.String(), nil
			}
			if p.peek() == '\\' {
				p.i++
				if err := p.readEscape(&b); err != nil {
					return "", err
				}
				continue
			}
			b.WriteByte(p.peek())
			p.i++
		}
		return "", p.errorf("unterminated string")
	}
	p.i++
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		if c == '\n' {
			return "", p.errorf("unterminated string")
		}
		if c == '"' {
			p.i++
			return b.String(), nil
		}
		if c == '\\' {
			p.i++
			if err := p.readEscape(&b); err != nil {
				return "", err
			}
			continue
		}
		b.WriteByte(c)
		p.i++
	}
	return "", p.errorf("unterminated string")
}

func (p *tomlScanner) readLiteralString() (string, error) {
	p.i++
	start := p.i
	for !p.eof() && p.peek() != '\'' {
		if p.peek() == '\n' {
			return "", p.errorf("unterminated string")
		}
		p.i++
	}
	if p.eof() {
		return "", p.errorf("unterminated string")
	}
	s := string(p.src[start:p.i])
	p.i++
	return s, nil
}

func (p *tomlScanner) readEscape(b *strings.Builder) error {
	if p.eof() {
		return p.errorf("unterminated escape")
	}
	c := p.peek()
	p.i++
	switch c {
	case '"', '\\':
		b.WriteByte(c)
	case 'n':
		b.WriteByte('\n')
	case 't':
		b.WriteByte('\t')
	case 'r':
		b.WriteByte('\r')
	case 'b':
		b.WriteByte('\b')
	case 'f':
		b.WriteByte('\f')
	case 'u', 'U':
		n := 4
		if c == 'U' {
			n = 8
		}
		if p.i+n > len(p.src) {
			return p.errorf("short unicode escape")
		}
		code, err := strconv.ParseUint(string(p.src[p.i:p.i+n]), 16, 32)
		if err != nil {
			return p.errorf("invalid unicode escape")
		}
		b.WriteRune(rune(code))
		p.i += n
	default:
		return p.errorf("unknown escape \\%c", c)
	}
	return nil
}

func (p *tomlScanner) readStringArray() ([]string, error) {
	if p.eof() || p.peek() != '[' {
		return nil, p.errorf("expected array")
	}
	p.i++
	var out []string
	for {
		p.skipSpaceAndComments()
		if p.eof() {
			return nil, p.errorf("unterminated array")
		}
		if p.peek() == ']' {
			p.i++
			return out, nil
		}
		if p.peek() != '"' && p.peek() != '\'' {
			return nil, p.errorf("array element must be a string")
		}
		var (
			s   string
			err error
		)
		if p.peek() == '"' {
			s, err = p.readString()
		} else {
			s, err = p.readLiteralString()
		}
		if err != nil {
			return nil, err
		}
		out = append(out, s)
		p.skipSpaceAndComments()
		if p.eof() {
			return nil, p.errorf("unterminated array")
		}
		switch p.peek() {
		case ',':
			p.i++
		case ']':
			p.i++
			return out, nil
		default:
			return nil, p.errorf("expected ',' or ']' in array")
		}
	}
}

// skipValue consumes one TOML value without interpreting it: balanced arrays
// and inline tables, quoted strings, or a bare token to end of line.
func (p *tomlScanner) skipValue() error {
	if p.eof() {
		return p.errorf("expected value")
	}
	switch p.peek() {
	case '"':
		_, err := p.readString()
		return err
	case '\'':
		_, err := p.readLiteralString()
		return err
	case '[', '{':
		return p.skipBalanced()
	default:
		for !p.eof() && p.peek() != '\n' && p.peek() != '\r' && p.peek() != '#' {
			p.i++
		}
		return nil
	}
}

func (p *tomlScanner) skipBalanced() error {
	var stack []byte
	pair := map[byte]byte{']': '[', '}': '{'}
	for !p.eof() {
		c := p.peek()
		switch c {
		case '#':
			for !p.eof() && p.peek() != '\n' {
				p.i++
			}
			continue
		case '"':
			if _, err := p.readString(); err != nil {
				return err
			}
			continue
		case '\'':
			if _, err := p.readLiteralString(); err != nil {
				return err
			}
			continue
		case '[', '{':
			stack = append(stack, c)
			p.i++
			continue
		case ']', '}':
			if len(stack) == 0 || stack[len(stack)-1] != pair[c] {
				return p.errorf("unbalanced %q", string(c))
			}
			stack = stack[:len(stack)-1]
			p.i++
			if len(stack) == 0 {
				return nil
			}
			continue
		default:
			p.i++
		}
	}
	return p.errorf("unterminated value")
}
