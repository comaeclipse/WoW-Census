package web

// Markdown copies of pages: a port of Markdown.php (itself a port of turndown 7.2
// and the parts of turndown-plugin-gfm the site uses). The rendered HTML is
// well-formed, so a small tree builder stands in for a DOM.

import (
	"errors"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// jsWS is JavaScript's \s.
const jsWS = `\x{0009}-\x{000D}\x{0020}\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

func isJSWS(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0D, r == 0x20, r == 0xA0, r == 0x1680, r >= 0x2000 && r <= 0x200A,
		r == 0x2028, r == 0x2029, r == 0x202F, r == 0x205F, r == 0x3000, r == 0xFEFF:
		return true
	}
	return false
}

func isASCIIWS(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' }

type hnode struct {
	typ                             int // 1 element, 3 text, 9 document
	name, data                      string
	parent, first, last, prev, next *hnode
	attrs                           map[string]string
	attrOrder                       []string
	isBlock, isCode, isBlank        bool
	flank                           [2]string
}

func newEl(name string) *hnode { return &hnode{typ: 1, name: name, attrs: map[string]string{}} }
func newText(s string) *hnode  { return &hnode{typ: 3, name: "#text", data: s} }

func (n *hnode) append(c *hnode) {
	if c.parent != nil {
		c.remove()
	}
	c.parent = n
	c.prev = n.last
	if n.last != nil {
		n.last.next = c
	} else {
		n.first = c
	}
	n.last = c
}

func (n *hnode) remove() {
	p := n.parent
	if p == nil {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		p.first = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		p.last = n.prev
	}
	n.parent, n.prev, n.next = nil, nil, nil
}

func (n *hnode) replaceWith(x *hnode) {
	p := n.parent
	if x.parent != nil {
		x.remove()
	}
	x.parent, x.prev, x.next = p, n.prev, n.next
	if n.prev != nil {
		n.prev.next = x
	} else {
		p.first = x
	}
	if n.next != nil {
		n.next.prev = x
	} else {
		p.last = x
	}
	n.parent, n.prev, n.next = nil, nil, nil
}

func (n *hnode) clear() {
	for c := n.first; c != nil; {
		nx := c.next
		c.parent, c.prev, c.next = nil, nil, nil
		c = nx
	}
	n.first, n.last = nil, nil
}

func (n *hnode) children(elementsOnly bool) []*hnode {
	var out []*hnode
	for c := n.first; c != nil; c = c.next {
		if !elementsOnly || c.typ == 1 {
			out = append(out, c)
		}
	}
	return out
}

func (n *hnode) text() string {
	if n.typ == 3 {
		return n.data
	}
	var b strings.Builder
	n.textInto(&b)
	return b.String()
}

func (n *hnode) textInto(b *strings.Builder) {
	for c := n.first; c != nil; c = c.next {
		if c.typ == 3 {
			b.WriteString(c.data)
		} else if c.typ == 1 {
			c.textInto(b)
		}
	}
}

func (n *hnode) setText(s string) {
	n.clear()
	if s != "" {
		n.append(newText(s))
	}
}

func (n *hnode) attr(name string) (string, bool) {
	if n.attrs == nil {
		return "", false
	}
	v, ok := n.attrs[name]
	return v, ok
}

func (n *hnode) hasClass(cls string) bool {
	v, ok := n.attr("class")
	if !ok {
		return false
	}
	for _, c := range strings.Fields(v) {
		if c == cls {
			return true
		}
	}
	return false
}

// find returns descendant elements in document order matching test.
func (n *hnode) find(test func(*hnode) bool) []*hnode {
	var out []*hnode
	var stack []*hnode
	for c := n.last; c != nil; c = c.prev {
		stack = append(stack, c)
	}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if x.typ != 1 {
			continue
		}
		if test(x) {
			out = append(out, x)
		}
		for c := x.last; c != nil; c = c.prev {
			stack = append(stack, c)
		}
	}
	return out
}

func (n *hnode) findFirst(test func(*hnode) bool) *hnode {
	var stack []*hnode
	for c := n.last; c != nil; c = c.prev {
		stack = append(stack, c)
	}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if x.typ != 1 {
			continue
		}
		if test(x) {
			return x
		}
		for c := x.last; c != nil; c = c.prev {
			stack = append(stack, c)
		}
	}
	return nil
}

var htmlVoid = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true, "input": true,
	"link": true, "meta": true, "param": true, "source": true, "track": true, "wbr": true, "keygen": true, "command": true}

func htmlDecode(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	return html.UnescapeString(s)
}

var (
	reMdClose = regexp.MustCompile(`^</([a-zA-Z][a-zA-Z0-9:-]*)\s*>`)
	reMdOpen  = regexp.MustCompile(`^<([a-zA-Z][a-zA-Z0-9:-]*)((?:\s+[^\s"'>/=]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>` + "`" + `]+))?)*)\s*(/?)>`)
	reMdAttr  = regexp.MustCompile(`([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
)

// htmlParse parses well-formed HTML into a document. Script and style bodies are raw text.
func htmlParse(src string) *hnode {
	doc := &hnode{typ: 9, name: "#document"}
	stack := []*hnode{doc}
	n := len(src)
	i := 0
	var text strings.Builder
	flush := func() {
		if text.Len() == 0 {
			return
		}
		top := stack[len(stack)-1]
		d := htmlDecode(text.String())
		if top.last != nil && top.last.typ == 3 {
			top.last.data += d
		} else {
			top.append(newText(d))
		}
		text.Reset()
	}
	for i < n {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			text.WriteString(src[i:])
			break
		}
		text.WriteString(src[i : i+lt])
		i += lt
		rest := src[i:]
		if strings.HasPrefix(rest, "<!--") {
			flush()
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				i = n
			} else {
				i = i + 4 + end + 3
			}
			continue
		}
		if strings.HasPrefix(rest, "<!") {
			flush()
			end := strings.IndexByte(rest, '>')
			if end < 0 {
				i = n
			} else {
				i += end + 1
			}
			continue
		}
		if m := reMdClose.FindStringSubmatch(rest); m != nil {
			flush()
			name := strings.ToUpper(m[1])
			for k := len(stack) - 1; k > 0; k-- {
				if stack[k].name == name {
					stack = stack[:k]
					break
				}
			}
			i += len(m[0])
			continue
		}
		if m := reMdOpen.FindStringSubmatch(rest); m != nil {
			flush()
			name := strings.ToLower(m[1])
			el := newEl(strings.ToUpper(name))
			for _, a := range reMdAttr.FindAllStringSubmatch(m[2], -1) {
				key := strings.ToLower(a[1])
				if _, dup := el.attrs[key]; !dup {
					el.attrs[key] = htmlDecode(a[2] + a[3] + a[4])
					el.attrOrder = append(el.attrOrder, key)
				}
			}
			stack[len(stack)-1].append(el)
			i += len(m[0])
			if name == "script" || name == "style" || name == "title" || name == "textarea" {
				closeAt := strings.Index(strings.ToLower(src[i:]), "</"+name)
				var raw string
				if closeAt < 0 {
					raw = src[i:]
				} else {
					raw = src[i : i+closeAt]
				}
				if raw != "" {
					if name == "title" || name == "textarea" {
						raw = htmlDecode(raw)
					}
					el.append(newText(raw))
				}
				if closeAt < 0 {
					i = n
				} else {
					gt := strings.IndexByte(src[i+closeAt:], '>')
					i = i + closeAt + gt + 1
				}
				continue
			}
			if !htmlVoid[name] && m[3] != "/" {
				stack = append(stack, el)
			}
			continue
		}
		text.WriteByte('<')
		i++
	}
	flush()
	return doc
}

// ---- turndown -------------------------------------------------------------

func nameSet(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

var (
	tdBlock = nameSet("ADDRESS", "ARTICLE", "ASIDE", "AUDIO", "BLOCKQUOTE", "BODY", "CANVAS", "CENTER", "DD", "DIR", "DIV", "DL", "DT", "FIELDSET",
		"FIGCAPTION", "FIGURE", "FOOTER", "FORM", "FRAMESET", "H1", "H2", "H3", "H4", "H5", "H6", "HEADER", "HGROUP", "HR", "HTML", "ISINDEX", "LI",
		"MAIN", "MENU", "NAV", "NOFRAMES", "NOSCRIPT", "OL", "OUTPUT", "P", "PRE", "SECTION", "TABLE", "TBODY", "TD", "TFOOT", "TH", "THEAD", "TR", "UL")
	tdVoid            = nameSet("AREA", "BASE", "BR", "COL", "COMMAND", "EMBED", "HR", "IMG", "INPUT", "KEYGEN", "LINK", "META", "PARAM", "SOURCE", "TRACK", "WBR")
	tdMeaningfulBlank = nameSet("A", "TABLE", "THEAD", "TBODY", "TFOOT", "TH", "TD", "IFRAME", "SCRIPT", "AUDIO", "VIDEO")
)

func tdIs(n *hnode, set map[string]bool) bool { return n.typ == 1 && set[n.name] }
func tdHas(n *hnode, set map[string]bool) bool {
	return n.findFirst(func(e *hnode) bool { return set[e.name] }) != nil
}

func tdTrim(s string) string { return strings.TrimFunc(s, isJSWS) }

func allJSWS(s string) bool {
	for _, r := range s {
		if !isJSWS(r) {
			return false
		}
	}
	return true
}

var (
	reTdDash    = regexp.MustCompile(`^-`)
	reTdPlus    = regexp.MustCompile(`^\+ `)
	reTdEq      = regexp.MustCompile(`^(=+)`)
	reTdHash    = regexp.MustCompile(`^(#{1,6}) `)
	reTdTilde   = regexp.MustCompile(`^~~~`)
	reTdQuote   = regexp.MustCompile(`^>`)
	reTdOrdered = regexp.MustCompile(`^(\d+)\. `)
)

func tdEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "*", `\*`)
	s = reTdDash.ReplaceAllString(s, `\-`)
	s = reTdPlus.ReplaceAllString(s, `\+ `)
	s = reTdEq.ReplaceAllString(s, `\$1`)
	s = reTdHash.ReplaceAllString(s, `\$1 `)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = reTdTilde.ReplaceAllString(s, `\~~~`)
	s = strings.NewReplacer("[", `\[`, "]", `\]`).Replace(s)
	s = reTdQuote.ReplaceAllString(s, `\>`)
	s = strings.ReplaceAll(s, "_", `\_`)
	return reTdOrdered.ReplaceAllString(s, `$1\. `)
}

var reCollapse = regexp.MustCompile(`[ \r\n\t]+`)

func tdCollapseWhitespace(element *hnode) {
	if element.first == nil || element.name == "PRE" {
		return
	}
	var prevText *hnode
	keepLeadingWs := false
	var prev *hnode
	next := func(prev, current *hnode) *hnode {
		if (prev != nil && prev.parent == current) || current.name == "PRE" {
			if current.next != nil {
				return current.next
			}
			return current.parent
		}
		if current.first != nil {
			return current.first
		}
		if current.next != nil {
			return current.next
		}
		return current.parent
	}
	remove := func(node *hnode) *hnode {
		nx := node.next
		if nx == nil {
			nx = node.parent
		}
		node.remove()
		return nx
	}
	node := next(nil, element)
	for node != element {
		if node.typ == 3 {
			text := reCollapse.ReplaceAllString(node.data, " ")
			if (prevText == nil || strings.HasSuffix(prevText.data, " ")) && !keepLeadingWs && strings.HasPrefix(text, " ") {
				text = text[1:]
			}
			if text == "" {
				node = remove(node)
				continue
			}
			node.data = text
			prevText = node
		} else if node.typ == 1 {
			if tdBlock[node.name] || node.name == "BR" {
				if prevText != nil {
					prevText.data = strings.TrimSuffix(prevText.data, " ")
				}
				prevText = nil
				keepLeadingWs = false
			} else if tdVoid[node.name] || node.name == "PRE" {
				prevText = nil
				keepLeadingWs = true
			} else if prevText != nil {
				keepLeadingWs = false
			}
		} else {
			node = remove(node)
			continue
		}
		nextNode := next(prev, node)
		prev = node
		node = nextNode
	}
	if prevText != nil {
		prevText.data = strings.TrimSuffix(prevText.data, " ")
		if prevText.data == "" {
			prevText.remove()
		}
	}
}

type tdEdges struct{ leading, leadingASCII, leadingNonASCII, trailing, trailingNonASCII, trailingASCII string }

// tdEdgeWhitespace is turndown's edgeWhitespace regex, worked by hand (RE2 has no lookahead).
func tdEdgeWhitespace(s string) tdEdges {
	rs := []rune(s)
	a := 0
	for a < len(rs) && isASCIIWS(rs[a]) {
		a++
	}
	l := a
	for l < len(rs) && isJSWS(rs[l]) {
		l++
	}
	if l == len(rs) {
		return tdEdges{leading: s, leadingASCII: string(rs[:a]), leadingNonASCII: string(rs[a:])}
	}
	t := len(rs)
	for t > l && isJSWS(rs[t-1]) {
		t--
	}
	ta := len(rs)
	for ta > t && isASCIIWS(rs[ta-1]) {
		ta--
	}
	return tdEdges{leading: string(rs[:l]), leadingASCII: string(rs[:a]), leadingNonASCII: string(rs[a:l]),
		trailing: string(rs[t:]), trailingNonASCII: string(rs[t:ta]), trailingASCII: string(rs[ta:])}
}

func tdFlanked(left bool, n *hnode) bool {
	sib := n.next
	if left {
		sib = n.prev
	}
	if sib == nil {
		return false
	}
	var s string
	if sib.typ == 3 {
		s = sib.data
	} else if sib.typ == 1 && !tdIs(sib, tdBlock) {
		s = sib.text()
	} else {
		return false
	}
	if left {
		return strings.HasSuffix(s, " ")
	}
	return strings.HasPrefix(s, " ")
}

func tdDecorate(n *hnode) {
	n.isBlock = tdIs(n, tdBlock)
	n.isCode = n.name == "CODE" || (n.parent != nil && n.parent.isCode)
	n.isBlank = n.typ == 1 && !tdIs(n, tdVoid) && !tdIs(n, tdMeaningfulBlank) && allJSWS(n.text()) && !tdHas(n, tdVoid) && !tdHas(n, tdMeaningfulBlank)
	if n.isBlock {
		n.flank = [2]string{}
		return
	}
	e := tdEdgeWhitespace(n.text())
	if e.leadingASCII != "" && tdFlanked(true, n) {
		e.leading = e.leadingNonASCII
	}
	if e.trailingASCII != "" && tdFlanked(false, n) {
		e.trailing = e.trailingNonASCII
	}
	n.flank = [2]string{e.leading, e.trailing}
}

func tdJoin(output, replacement string) string {
	s1 := strings.TrimRight(output, "\n")
	s2 := strings.TrimLeft(replacement, "\n")
	nls := len(output) - len(s1)
	if k := len(replacement) - len(s2); k > nls {
		nls = k
	}
	if nls > 2 {
		nls = 2
	}
	return s1 + "\n\n"[:nls] + s2
}

func tdProcess(parent *hnode) string {
	output := ""
	for _, n := range parent.children(false) {
		tdDecorate(n)
		replacement := ""
		if n.typ == 3 {
			if n.isCode {
				replacement = n.data
			} else {
				replacement = tdEscape(n.data)
			}
		} else if n.typ == 1 {
			replacement = tdReplacementForNode(n)
		}
		output = tdJoin(output, replacement)
	}
	return output
}

func tdIsHeadingRow(tr *hnode) bool {
	if tr == nil {
		return false
	}
	p := tr.parent
	if p.name == "THEAD" {
		return true
	}
	if p.first != tr {
		return false
	}
	firstTbody := p.name == "TBODY" && (p.prev == nil || (p.prev.name == "THEAD" && allJSWS(p.prev.text())))
	if p.name != "TABLE" && !firstTbody {
		return false
	}
	for _, c := range tr.children(false) {
		if c.name != "TH" {
			return false
		}
	}
	return true
}

func tdTableRows(table *hnode) []*hnode {
	var head, body, foot []*hnode
	for _, c := range table.children(true) {
		switch c.name {
		case "TR":
			body = append(body, c)
		case "THEAD", "TBODY", "TFOOT":
			for _, r := range c.children(true) {
				if r.name != "TR" {
					continue
				}
				switch c.name {
				case "THEAD":
					head = append(head, r)
				case "TFOOT":
					foot = append(foot, r)
				default:
					body = append(body, r)
				}
			}
		}
	}
	return append(append(head, body...), foot...)
}

func tdCell(content string, n *hnode) string {
	if n.parent.first == n {
		return "| " + content + " |"
	}
	return " " + content + " |"
}

var errNoHeadingRow = errors.New("table without a heading row")

func tdReplacementForNode(n *hnode) string {
	content := tdProcess(n)
	if n.flank[0] != "" || n.flank[1] != "" {
		content = tdTrim(content)
	}
	return n.flank[0] + tdRule(content, n) + n.flank[1]
}

var (
	reTdHrefEsc  = regexp.MustCompile(`([<>()])`)
	reTdTitleNls = regexp.MustCompile(`(\n+\s*)+`)
	reLineStart  = regexp.MustCompile(`(?m)^`)
)

func tdRule(content string, n *hnode) string {
	if n.isBlank {
		if n.isBlock {
			return "\n\n"
		}
		return ""
	}
	name := n.name
	switch name {
	case "THEAD", "TBODY", "TFOOT":
		return content
	case "TABLE":
		rows := tdTableRows(n)
		var first *hnode
		if len(rows) > 0 {
			first = rows[0]
		}
		if tdIsHeadingRow(first) {
			if at := strings.Index(content, "\n\n"); at >= 0 {
				content = content[:at] + "\n" + content[at+2:]
			}
			return "\n\n" + content + "\n\n"
		}
		panic(errNoHeadingRow)
	case "TR":
		border := ""
		if tdIsHeadingRow(n) {
			align := map[string]string{"left": ":--", "right": "--:", "center": ":-:"}
			for _, c := range n.children(false) {
				a, _ := c.attr("align")
				a = strings.ToLower(a)
				cell := "---"
				if a != "" {
					if v, ok := align[a]; ok {
						cell = v
					}
				}
				border += tdCell(cell, c)
			}
		}
		if border != "" {
			return "\n" + content + "\n" + border
		}
		return "\n" + content
	case "TH", "TD":
		return tdCell(content, n)
	case "DEL", "S", "STRIKE":
		return "~" + content + "~"
	case "P":
		return "\n\n" + content + "\n\n"
	case "BR":
		return "  \n"
	case "H1", "H2", "H3", "H4", "H5", "H6":
		level, _ := strconv.Atoi(name[1:])
		return "\n\n" + strings.Repeat("#", level) + " " + content + "\n\n"
	case "BLOCKQUOTE":
		return "\n\n" + reLineStart.ReplaceAllString(strings.Trim(content, "\n"), "> ") + "\n\n"
	case "UL", "OL":
		p := n.parent
		if p.name == "LI" {
			kids := p.children(true)
			if len(kids) > 0 && kids[len(kids)-1] == n {
				return "\n" + content
			}
		}
		return "\n\n" + content + "\n\n"
	case "LI":
		prefix := "-   "
		p := n.parent
		if p.name == "OL" {
			index := 0
			for i, c := range p.children(true) {
				if c == n {
					index = i
					break
				}
			}
			if start, ok := p.attr("start"); ok && start != "" {
				s, _ := strconv.Atoi(start)
				prefix = strconv.Itoa(s+index) + ".  "
			} else {
				prefix = strconv.Itoa(index+1) + ".  "
			}
		}
		isParagraph := strings.HasSuffix(content, "\n")
		content = strings.Trim(content, "\n")
		if isParagraph {
			content += "\n"
		}
		content = strings.ReplaceAll(content, "\n", "\n"+strings.Repeat(" ", len(prefix)))
		if n.next != nil {
			return prefix + content + "\n"
		}
		return prefix + content
	case "HR":
		return "\n\n* * *\n\n"
	case "A":
		if href, _ := n.attr("href"); href != "" {
			dest := reTdHrefEsc.ReplaceAllString(href, `\$1`)
			if strings.Contains(dest, " ") {
				dest = "<" + dest + ">"
			}
			title, _ := n.attr("title")
			if title != "" {
				title = strings.ReplaceAll(reTdTitleNls.ReplaceAllString(title, "\n"), `"`, `\"`)
			}
			if title != "" {
				return "[" + content + "](" + dest + ` "` + title + `")`
			}
			return "[" + content + "](" + dest + ")"
		}
	case "EM", "I":
		if tdTrim(content) == "" {
			return ""
		}
		return "_" + content + "_"
	case "STRONG", "B":
		if tdTrim(content) == "" {
			return ""
		}
		return "**" + content + "**"
	case "CODE", "PRE", "IMG":
		panic(errors.New("unported turndown rule for <" + name + ">"))
	}
	if n.isBlock {
		return "\n\n" + content + "\n\n"
	}
	return content
}

func turndown(root *hnode) string {
	tdCollapseWhitespace(root)
	out := tdProcess(root)
	out = strings.TrimLeft(out, "\t\r\n")
	return strings.TrimRightFunc(out, isJSWS)
}

func mdMergeText(n *hnode) {
	c := n.first
	for c != nil {
		if c.typ == 3 {
			for c.next != nil && c.next.typ == 3 {
				c.data += c.next.data
				c.next.remove()
			}
			if c.data == "" {
				nx := c.next
				c.remove()
				c = nx
				continue
			}
		} else if c.typ == 1 {
			mdMergeText(c)
		}
		c = c.next
	}
}

func inPtitle(e *hnode) bool {
	for p := e.parent; p != nil; p = p.parent {
		if p.hasClass("ptitle") {
			return true
		}
	}
	return false
}

var mdRemovedTags = nameSet("SCRIPT", "STYLE", "NAV", "HEADER", "FOOTER", "BUTTON", "SELECT", "IMG")

// htmlToMarkdown is the Markdown copy of one old-skin page; extra (the talents
// page's summary tables) is appended when the page has a talent filter.
func htmlToMarkdown(src string, extra func() string) (md string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	doc := htmlParse(src)
	title := ""
	if t := doc.findFirst(func(e *hnode) bool { return e.name == "TITLE" }); t != nil {
		title = tdTrim(t.text())
	}
	if title == "" {
		title = "WoWCensus"
	}
	description, canonical := "", ""
	if m := doc.findFirst(func(e *hnode) bool { v, _ := e.attr("name"); return e.name == "META" && v == "description" }); m != nil {
		description, _ = m.attr("content")
	}
	if l := doc.findFirst(func(e *hnode) bool { v, _ := e.attr("rel"); return e.name == "LINK" && v == "canonical" }); l != nil {
		canonical, _ = l.attr("href")
	}
	hasTalents := doc.findFirst(func(e *hnode) bool {
		id, _ := e.attr("id")
		_, src := e.attr("data-src")
		return id == "talent-content" && src
	}) != nil

	removed := doc.find(func(e *hnode) bool {
		return mdRemovedTags[e.name] || e.hasClass("crt") || e.hasClass("site-notice") || e.hasClass("page-controls") ||
			e.hasClass("talent-filters") || e.hasClass("gear-filters") || (e.name == "A" && inPtitle(e))
	})
	for _, e := range removed {
		e.remove()
	}
	for _, e := range doc.find(func(e *hnode) bool { return e.hasClass("ptitle") }) {
		h := newEl("H2")
		h.setText(e.text())
		e.replaceWith(h)
	}
	for _, e := range doc.find(func(e *hnode) bool { return e.hasClass("tile") }) {
		part := func(c string) string {
			if x := e.findFirst(func(y *hnode) bool { return y.hasClass(c) }); x != nil {
				return tdTrim(x.text())
			}
			return ""
		}
		label, value, detail := part("k"), part("v"), part("s")
		if label != "" && value != "" {
			s := label + ": " + value
			if detail != "" {
				s += " (" + detail + ")"
			}
			e.setText(s)
		}
	}
	for _, grid := range doc.find(func(e *hnode) bool { return e.hasClass("gear-top-grid") }) {
		table := newEl("TABLE")
		thead, headRow := newEl("THEAD"), newEl("TR")
		for _, h := range []string{"Slot", "Most equipped item", "Players"} {
			th := newEl("TH")
			th.setText(h)
			headRow.append(th)
		}
		thead.append(headRow)
		table.append(thead)
		tbody := newEl("TBODY")
		table.append(tbody)
		for _, item := range grid.find(func(e *hnode) bool { return e.hasClass("gear-top-item") }) {
			row := newEl("TR")
			var cells []*hnode
			for _, c := range []string{"gear-top-slot", "gear-top-name", "gear-top-count"} {
				td := newEl("TD")
				if f := item.findFirst(func(e *hnode) bool { return e.hasClass(c) }); f != nil {
					td.setText(f.text())
				}
				row.append(td)
				cells = append(cells, td)
			}
			a := newEl("A")
			a.attrs["href"], _ = item.attr("href")
			a.setText(cells[1].text())
			cells[1].clear()
			cells[1].append(a)
			tbody.append(row)
		}
		grid.replaceWith(table)
	}
	body := doc.findFirst(func(e *hnode) bool { return e.hasClass("wrap") })
	if body == nil {
		body = doc.findFirst(func(e *hnode) bool { return e.name == "BODY" })
	}
	root := newEl("X-TURNDOWN")
	if body != nil {
		for _, c := range body.children(false) {
			root.append(c)
		}
	}
	mdMergeText(root)
	content := tdTrim(turndown(root))
	front := []string{"---", "title: " + jsonString(title)}
	if description != "" {
		front = append(front, "description: "+jsonString(description))
	}
	if canonical != "" {
		front = append(front, "url: "+jsonString(canonical))
	}
	front = append(front, "---", "", "# "+title, "")
	md = strings.Join(front, "\n") + content + "\n"
	if hasTalents && extra != nil {
		md += "\n" + extra() + "\n"
	}
	return md, nil
}
