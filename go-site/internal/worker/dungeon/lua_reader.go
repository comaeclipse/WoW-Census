package dungeon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Data-only Lua table reader matching tools/build-forever-dungeons.py.
// It extracts top-level `lhs = {...}` assignments from ForeverDungeonJournal
// addon Lua files (Data/Dungeons.lua, Data/Bosses.lua) and player
// ForeverDungeonJournal.lua SavedVariables without evaluating any Lua code.

type luaTokKind int

const (
	tokEOF luaTokKind = iota
	tokStr
	tokNum
	tokName
	tokOp
)

type luaTok struct {
	kind luaTokKind
	str  string
	num  any // int64 or float64
}

type luaAssign struct {
	Target string
	Value  any
}

func luaAssignments(text string) ([]luaAssign, error) {
	toks, err := luaTokenize(text)
	if err != nil {
		return nil, err
	}
	r := &luaReader{t: toks}
	var out []luaAssign
	for r.peek(0).kind != tokEOF {
		if r.peek(0).kind != tokName {
			r.take()
			continue
		}
		lhs := r.take().str
		for {
			if r.peek(0).kind == tokOp && r.peek(0).str == "." && r.peek(1).kind == tokName {
				r.take()
				lhs += "." + r.take().str
			} else if r.peek(0).kind == tokOp && r.peek(0).str == "[" && r.peek(1).kind == tokStr &&
				r.peek(2).kind == tokOp && r.peek(2).str == "]" {
				r.take()
				key := r.take().str
				r.take()
				b, _ := json.Marshal(key)
				lhs += "[" + string(b) + "]"
			} else {
				break
			}
		}
		if r.peek(0).kind == tokOp && r.peek(0).str == "=" && r.peek(1).kind == tokOp && r.peek(1).str == "{" {
			r.take()
			val, err := r.table()
			if err != nil {
				return nil, err
			}
			out = append(out, luaAssign{Target: lhs, Value: val})
		}
	}
	return out, nil
}

func luaTokenize(text string) ([]luaTok, error) {
	// Strip UTF-8 BOM if present.
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	n := len(text)
	pos := 0
	toks := make([]luaTok, 0, len(text)/8)
	for pos < n {
		c := text[pos]
		// Whitespace
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f' {
			pos++
			continue
		}
		// Comments: --[=[...]=] or --[^\n]*
		if c == '-' && pos+1 < n && text[pos+1] == '-' {
			pos += 2
			if pos < n && text[pos] == '[' {
				if eq, ok := matchLongBracket(text, pos); ok {
					start := pos + 2 + eq
					closeSeq := "]" + strings.Repeat("=", eq) + "]"
					idx := strings.Index(text[start:], closeSeq)
					if idx < 0 {
						return nil, fmt.Errorf("unterminated Lua block comment at offset %d", pos)
					}
					pos = start + idx + len(closeSeq)
					continue
				}
			}
			for pos < n && text[pos] != '\n' {
				pos++
			}
			continue
		}
		// Quoted string
		if c == '"' || c == '\'' {
			s, next, err := readLuaQuotedString(text, pos)
			if err != nil {
				return nil, err
			}
			toks = append(toks, luaTok{kind: tokStr, str: s})
			pos = next
			continue
		}
		// Long string: [=[...]=]
		if c == '[' {
			if eq, ok := matchLongBracket(text, pos); ok {
				start := pos + 2 + eq
				closeSeq := "]" + strings.Repeat("=", eq) + "]"
				idx := strings.Index(text[start:], closeSeq)
				if idx < 0 {
					return nil, fmt.Errorf("unterminated Lua long string at offset %d", pos)
				}
				body := strings.TrimLeft(text[start:start+idx], "\n")
				toks = append(toks, luaTok{kind: tokStr, str: body})
				pos = start + idx + len(closeSeq)
				continue
			}
		}
		// Number: 0x..., digits, .digits
		if (c >= '0' && c <= '9') || (c == '.' && pos+1 < n && text[pos+1] >= '0' && text[pos+1] <= '9') {
			val, next, err := readLuaNumber(text, pos)
			if err != nil {
				return nil, err
			}
			toks = append(toks, luaTok{kind: tokNum, num: val})
			pos = next
			continue
		}
		// Identifier
		if isLuaIdentStart(c) {
			start := pos
			pos++
			for pos < n && isLuaIdentCont(text[pos]) {
				pos++
			}
			toks = append(toks, luaTok{kind: tokName, str: text[start:pos]})
			continue
		}
		// Two-character operators
		if pos+1 < n {
			two := text[pos : pos+2]
			if two == ".." || two == "==" || two == "~=" || two == "<=" || two == ">=" {
				toks = append(toks, luaTok{kind: tokOp, str: two})
				pos += 2
				continue
			}
		}
		// Single-character operators
		if strings.IndexByte("{}[]=,;().:+-*/#<>%^", c) >= 0 {
			toks = append(toks, luaTok{kind: tokOp, str: string(c)})
			pos++
			continue
		}
		end := pos + 40
		if end > n {
			end = n
		}
		return nil, fmt.Errorf("unreadable Lua at offset %d: %q", pos, text[pos:end])
	}
	return toks, nil
}

func matchLongBracket(text string, pos int) (int, bool) {
	if pos >= len(text) || text[pos] != '[' {
		return 0, false
	}
	i := pos + 1
	for i < len(text) && text[i] == '=' {
		i++
	}
	if i < len(text) && text[i] == '[' {
		return i - (pos + 1), true
	}
	return 0, false
}

func readLuaQuotedString(text string, pos int) (string, int, error) {
	quote := text[pos]
	i := pos + 1
	n := len(text)
	var out strings.Builder
	for i < n {
		c := text[i]
		if c == quote {
			return out.String(), i + 1, nil
		}
		if c == '\\' && i+1 < n {
			next := text[i+1]
			if next >= '0' && next <= '9' {
				j := i + 1
				val := 0
				for j < n && j < i+4 && text[j] >= '0' && text[j] <= '9' {
					val = val*10 + int(text[j]-'0')
					j++
				}
				out.WriteRune(rune(val))
				i = j
				continue
			}
			switch next {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
				out.WriteByte('\r')
			case '\\':
				out.WriteByte('\\')
			case '"':
				out.WriteByte('"')
			case '\'':
				out.WriteByte('\'')
			case 'a':
				out.WriteByte('\a')
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			case 'v':
				out.WriteByte('\v')
			case '\n':
				out.WriteByte('\n')
			default:
				out.WriteByte(next)
			}
			i += 2
			continue
		}
		out.WriteByte(c)
		i++
	}
	return "", i, fmt.Errorf("unterminated Lua string at offset %d", pos)
}

func readLuaNumber(text string, pos int) (any, int, error) {
	n := len(text)
	start := pos
	if text[pos] == '0' && pos+1 < n && (text[pos+1] == 'x' || text[pos+1] == 'X') {
		pos += 2
		for pos < n && isHexDigit(text[pos]) {
			pos++
		}
		v, err := strconv.ParseInt(text[start+2:pos], 16, 64)
		if err != nil {
			return nil, pos, err
		}
		return v, pos, nil
	}
	isFloat := false
	for pos < n && text[pos] >= '0' && text[pos] <= '9' {
		pos++
	}
	if pos < n && text[pos] == '.' && (pos+1 >= n || text[pos+1] != '.') {
		isFloat = true
		pos++
		for pos < n && text[pos] >= '0' && text[pos] <= '9' {
			pos++
		}
	}
	if pos < n && (text[pos] == 'e' || text[pos] == 'E') {
		isFloat = true
		pos++
		if pos < n && (text[pos] == '+' || text[pos] == '-') {
			pos++
		}
		for pos < n && text[pos] >= '0' && text[pos] <= '9' {
			pos++
		}
	}
	raw := text[start:pos]
	if isFloat {
		f, err := strconv.ParseFloat(raw, 64)
		return f, pos, err
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	return v, pos, err
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isLuaIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isLuaIdentCont(c byte) bool {
	return isLuaIdentStart(c) || (c >= '0' && c <= '9')
}

type luaReader struct {
	t []luaTok
	i int
}

func (r *luaReader) peek(k int) luaTok {
	j := r.i + k
	if j < len(r.t) {
		return r.t[j]
	}
	return luaTok{kind: tokEOF}
}

func (r *luaReader) take() luaTok {
	tok := r.peek(0)
	r.i++
	return tok
}

func (r *luaReader) expect(kind luaTokKind, op string) (luaTok, error) {
	tok := r.take()
	if tok.kind != kind || (op != "" && tok.str != op) {
		return tok, fmt.Errorf("expected %q, got %v", op, tok)
	}
	return tok, nil
}

func (r *luaReader) value() (any, error) {
	tok := r.peek(0)
	var out any
	var err error
	switch {
	case tok.kind == tokOp && tok.str == "{":
		out, err = r.table()
		if err != nil {
			return nil, err
		}
	case tok.kind == tokStr:
		r.take()
		out = tok.str
	case tok.kind == tokNum:
		r.take()
		out = tok.num
	case tok.kind == tokOp && tok.str == "-" && r.peek(1).kind == tokNum:
		r.take()
		nt := r.take()
		switch v := nt.num.(type) {
		case int64:
			out = -v
		case float64:
			out = -v
		}
	case tok.kind == tokName && (tok.str == "true" || tok.str == "false" || tok.str == "nil"):
		r.take()
		switch tok.str {
		case "true":
			out = true
		case "false":
			out = false
		default:
			out = nil
		}
	default:
		r.skipExpr()
		return nil, nil
	}
	next := r.peek(0)
	if next.kind == tokOp && next.str != "," && next.str != ";" && next.str != "}" && next.str != ")" && next.str != "]" {
		r.skipExpr()
		return nil, nil
	}
	return out, nil
}

func (r *luaReader) skipExpr() {
	depth := 0
	for {
		tok := r.peek(0)
		if tok.kind == tokEOF {
			return
		}
		if tok.kind == tokOp {
			switch tok.str {
			case "{", "(", "[":
				depth++
			case "}", ")", "]":
				if depth == 0 {
					return
				}
				depth--
			case ",", ";":
				if depth == 0 {
					return
				}
			}
		}
		r.take()
	}
}

func (r *luaReader) table() (any, error) {
	if _, err := r.expect(tokOp, "{"); err != nil {
		return nil, err
	}
	var arr []any
	obj := map[any]any{}
	for !(r.peek(0).kind == tokOp && r.peek(0).str == "}") {
		if r.peek(0).kind == tokEOF {
			return nil, fmt.Errorf("unterminated Lua table")
		}
		tok := r.peek(0)
		if tok.kind == tokOp && tok.str == "[" {
			r.take()
			key, err := r.value()
			if err != nil {
				return nil, err
			}
			if _, err := r.expect(tokOp, "]"); err != nil {
				return nil, err
			}
			if _, err := r.expect(tokOp, "="); err != nil {
				return nil, err
			}
			val, err := r.value()
			if err != nil {
				return nil, err
			}
			if key != nil {
				obj[key] = val
			}
		} else if tok.kind == tokName && r.peek(1).kind == tokOp && r.peek(1).str == "=" {
			r.take()
			r.take()
			val, err := r.value()
			if err != nil {
				return nil, err
			}
			obj[tok.str] = val
		} else {
			val, err := r.value()
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if r.peek(0).kind == tokOp && (r.peek(0).str == "," || r.peek(0).str == ";") {
			r.take()
		}
	}
	if _, err := r.expect(tokOp, "}"); err != nil {
		return nil, err
	}
	if len(obj) > 0 && len(arr) > 0 {
		for idx, v := range arr {
			k := int64(idx + 1)
			if _, exists := obj[k]; !exists {
				obj[k] = v
			}
		}
		return obj, nil
	}
	if len(obj) > 0 {
		return obj, nil
	}
	return arr, nil
}
