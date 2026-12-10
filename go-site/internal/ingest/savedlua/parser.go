// Package savedlua parses the serialized data subset emitted by WoW. It never
// invokes Lua, evaluates expressions, or accepts functions/calls/metatables.
package savedlua

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Table map[string]any
type parser struct {
	b               []byte
	p, depth, nodes int
}

func Parse(b []byte) (Table, error) {
	if len(b) > 256<<20 {
		return nil, fmt.Errorf("save exceeds parse budget")
	}
	p := &parser{b: b}
	out := Table{}
	if len(b) >= 3 && string(b[:3]) == "\xef\xbb\xbf" {
		p.p = 3
	}
	for {
		p.ws()
		if p.p == len(b) {
			break
		}
		name := p.identifier()
		if name == "" {
			return nil, p.err("expected saved variable assignment")
		}
		p.ws()
		if !p.take('=') {
			return nil, p.err("expected =")
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		out[name] = v
		p.ws()
		p.take(';')
	}
	return out, nil
}
func (p *parser) err(s string) error { return fmt.Errorf("saved variables byte %d: %s", p.p, s) }
func (p *parser) take(b byte) bool {
	if p.p < len(p.b) && p.b[p.p] == b {
		p.p++
		return true
	}
	return false
}
func (p *parser) ws() {
	for p.p < len(p.b) {
		b := p.b[p.p]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			p.p++
			continue
		}
		if p.p+1 < len(p.b) && string(p.b[p.p:p.p+2]) == "--" {
			for p.p < len(p.b) && p.b[p.p] != '\n' {
				p.p++
			}
			continue
		}
		break
	}
}
func ident(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' }
func (p *parser) identifier() string {
	start := p.p
	if start >= len(p.b) || !ident(p.b[start]) {
		return ""
	}
	p.p++
	for p.p < len(p.b) && (ident(p.b[p.p]) || p.b[p.p] >= '0' && p.b[p.p] <= '9') {
		p.p++
	}
	return string(p.b[start:p.p])
}
func (p *parser) value() (any, error) {
	p.ws()
	p.nodes++
	if p.nodes > 5000000 {
		return nil, p.err("node budget exceeded")
	}
	if p.p >= len(p.b) {
		return nil, p.err("truncated value")
	}
	switch p.b[p.p] {
	case '{':
		return p.table()
	case '"', '\'':
		return p.str()
	}
	if ident(p.b[p.p]) {
		word := p.identifier()
		switch word {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "nil":
			return nil, nil
		default:
			return nil, p.err("expressions are not saved data")
		}
	}
	start := p.p
	for p.p < len(p.b) && strings.ContainsRune("0123456789.-+eExXaAbBcCdDfF", rune(p.b[p.p])) {
		p.p++
	}
	if start == p.p {
		return nil, p.err("unexpected token")
	}
	raw := string(p.b[start:p.p])
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return n, nil
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, p.err("invalid number")
	}
	return n, nil
}
func (p *parser) str() (string, error) {
	quote := p.b[p.p]
	p.p++
	out := make([]byte, 0)
	for p.p < len(p.b) {
		b := p.b[p.p]
		p.p++
		if b == quote {
			if !utf8.Valid(out) {
				return "", p.err("invalid UTF-8 string")
			}
			return string(out), nil
		}
		if b != '\\' {
			out = append(out, b)
			continue
		}
		if p.p == len(p.b) {
			break
		}
		e := p.b[p.p]
		p.p++
		switch e {
		case 'a':
			out = append(out, 7)
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'v':
			out = append(out, 11)
		case '\\', '"', '\'':
			out = append(out, e)
		case '\n':
			out = append(out, '\n')
		default:
			if e < '0' || e > '9' {
				return "", p.err("unsupported string escape")
			}
			n := int(e - '0')
			for i := 1; i < 3 && p.p < len(p.b) && p.b[p.p] >= '0' && p.b[p.p] <= '9'; i++ {
				n = n*10 + int(p.b[p.p]-'0')
				p.p++
			}
			if n > 255 {
				return "", p.err("invalid byte escape")
			}
			out = append(out, byte(n))
		}
	}
	return "", p.err("unterminated string")
}
func (p *parser) table() (Table, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 128 {
		return nil, p.err("depth budget exceeded")
	}
	p.p++
	out := Table{}
	next := 1
	for {
		p.ws()
		if p.take('}') {
			return out, nil
		}
		if p.p == len(p.b) {
			return nil, p.err("unterminated table")
		}
		key := ""
		if p.take('[') {
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			switch k := v.(type) {
			case string:
				key = k
			case int64:
				key = strconv.FormatInt(k, 10)
			default:
				return nil, p.err("invalid table key")
			}
			p.ws()
			if !p.take(']') {
				return nil, p.err("expected ]")
			}
			p.ws()
			if !p.take('=') {
				return nil, p.err("expected =")
			}
		} else {
			mark := p.p
			candidate := p.identifier()
			p.ws()
			if candidate != "" && p.take('=') {
				key = candidate
			} else {
				p.p = mark
				key = strconv.Itoa(next)
				next++
			}
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		out[key] = v
		p.ws()
		if p.take(',') || p.take(';') {
			continue
		}
		if p.p >= len(p.b) || p.b[p.p] != '}' {
			return nil, p.err("expected table separator")
		}
	}
}

func T(v any) Table {
	if t, ok := v.(Table); ok {
		return t
	}
	return Table{}
}
func S(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
func N(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}
