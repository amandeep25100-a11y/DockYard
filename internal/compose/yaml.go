// Package compose reads Docker Compose files as untrusted configuration.
//
// Only a documented subset is understood, and nothing is executed: a Compose file
// is converted into Dockyard service definitions after passing a security
// validation layer. The YAML reader below intentionally implements a small,
// conservative subset (block mappings, block lists, scalar flow lists and
// scalars) because Dockyard must not silently accept syntax it does not fully
// understand — anything else is a parse error that names the line.
package compose

import (
	"fmt"
	"strings"
)

type nodeKind int

const (
	scalarNode nodeKind = iota
	mapNode
	listNode
)

type node struct {
	kind   nodeKind
	scalar string
	keys   []string
	m      map[string]*node
	list   []*node
	line   int
}

func (n *node) get(key string) *node {
	if n == nil || n.kind != mapNode {
		return nil
	}
	return n.m[key]
}

func (n *node) str() string {
	if n == nil || n.kind != scalarNode {
		return ""
	}
	return n.scalar
}

func (n *node) strs() []string {
	if n == nil {
		return nil
	}
	if n.kind == scalarNode {
		if n.scalar == "" {
			return nil
		}
		return []string{n.scalar}
	}
	if n.kind != listNode {
		return nil
	}
	out := make([]string, 0, len(n.list))
	for _, item := range n.list {
		if item.kind == scalarNode && item.scalar != "" {
			out = append(out, item.scalar)
		}
	}
	return out
}

func (n *node) fields() map[string]string {
	out := map[string]string{}
	if n == nil || n.kind != mapNode {
		return out
	}
	for _, k := range n.keys {
		if v := n.m[k]; v != nil && v.kind == scalarNode {
			out[k] = v.scalar
		}
	}
	return out
}

type yline struct {
	indent int
	text   string
	num    int
}

// parseYAML parses the supported subset.
func parseYAML(src string) (*node, error) {
	lines, err := lexYAML(src)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return &node{kind: mapNode, m: map[string]*node{}}, nil
	}
	i := 0
	root, err := parseBlock(lines, &i, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if i != len(lines) {
		return nil, fmt.Errorf("line %d: unexpected indentation", lines[i].num)
	}
	return root, nil
}

func lexYAML(src string) ([]yline, error) {
	var out []yline
	for i, raw := range strings.Split(src, "\n") {
		num := i + 1
		line := strings.TrimRight(raw, "\r")
		if strings.Contains(line, "\t") {
			return nil, fmt.Errorf("line %d: tabs are not valid indentation", num)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" || trimmed == "..." {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		text := stripComment(strings.TrimSpace(line))
		if text == "" {
			continue
		}
		out = append(out, yline{indent: indent, text: text, num: num})
	}
	return out, nil
}

// stripComment removes a trailing comment, leaving quoted text intact.
func stripComment(s string) string {
	var quote rune
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '#':
			if i == 0 || s[i-1] == ' ' {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

func isListLine(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

func parseBlock(lines []yline, i *int, indent int) (*node, error) {
	if *i >= len(lines) {
		return &node{kind: scalarNode}, nil
	}
	if isListLine(lines[*i].text) {
		return parseList(lines, i, indent)
	}
	return parseMap(lines, i, indent)
}

func parseList(lines []yline, i *int, indent int) (*node, error) {
	out := &node{kind: listNode, line: lines[*i].num}
	for *i < len(lines) && lines[*i].indent == indent && isListLine(lines[*i].text) {
		cur := lines[*i]
		rest := strings.TrimSpace(strings.TrimPrefix(cur.text, "-"))
		*i++
		if rest == "" {
			if *i < len(lines) && lines[*i].indent > indent {
				child, err := parseBlock(lines, i, lines[*i].indent)
				if err != nil {
					return nil, err
				}
				out.list = append(out.list, child)
				continue
			}
			out.list = append(out.list, &node{kind: scalarNode, line: cur.num})
			continue
		}
		if k, v, ok := splitEntry(rest); ok {
			// "- key: value" starts a mapping item; following lines that are
			// indented deeper than the dash continue that mapping.
			m := &node{kind: mapNode, m: map[string]*node{}, line: cur.num}
			if err := addEntry(m, k, v, cur.num); err != nil {
				return nil, err
			}
			if v == "" && *i < len(lines) && lines[*i].indent > indent {
				child, err := parseBlock(lines, i, lines[*i].indent)
				if err != nil {
					return nil, err
				}
				m.m[k] = child
			}
			for *i < len(lines) && lines[*i].indent > indent {
				nxt := lines[*i]
				if isListLine(nxt.text) {
					return nil, fmt.Errorf("line %d: a list cannot continue a mapping item", nxt.num)
				}
				k2, v2, ok := splitEntry(nxt.text)
				if !ok {
					return nil, fmt.Errorf("line %d: expected \"key: value\"", nxt.num)
				}
				*i++
				if err := addEntry(m, k2, v2, nxt.num); err != nil {
					return nil, err
				}
				if v2 == "" && *i < len(lines) && lines[*i].indent > nxt.indent {
					child, err := parseBlock(lines, i, lines[*i].indent)
					if err != nil {
						return nil, err
					}
					m.m[k2] = child
				}
			}
			out.list = append(out.list, m)
			continue
		}
		out.list = append(out.list, scalarOf(rest, cur.num))
	}
	return out, nil
}

func parseMap(lines []yline, i *int, indent int) (*node, error) {
	out := &node{kind: mapNode, m: map[string]*node{}, line: lines[*i].num}
	for *i < len(lines) && lines[*i].indent == indent {
		cur := lines[*i]
		if isListLine(cur.text) {
			return nil, fmt.Errorf("line %d: unexpected list item", cur.num)
		}
		k, v, ok := splitEntry(cur.text)
		if !ok {
			return nil, fmt.Errorf("line %d: expected \"key: value\", got %q", cur.num, cur.text)
		}
		*i++
		if err := addEntry(out, k, v, cur.num); err != nil {
			return nil, err
		}
		if v == "" && *i < len(lines) && lines[*i].indent > indent {
			child, err := parseBlock(lines, i, lines[*i].indent)
			if err != nil {
				return nil, err
			}
			out.m[k] = child
		}
	}
	return out, nil
}

func addEntry(m *node, key, value string, line int) error {
	key = unquote(strings.TrimSpace(key))
	if key == "" {
		return fmt.Errorf("line %d: empty key", line)
	}
	if _, exists := m.m[key]; exists {
		return fmt.Errorf("line %d: key %q appears twice", line, key)
	}
	m.keys = append(m.keys, key)
	if value == "" {
		m.m[key] = &node{kind: scalarNode, line: line}
		return nil
	}
	m.m[key] = scalarOf(value, line)
	return nil
}

func scalarOf(v string, line int) *node {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
		inner := strings.TrimSpace(v[1 : len(v)-1])
		out := &node{kind: listNode, line: line}
		if inner == "" {
			return out
		}
		for _, part := range splitFlow(inner) {
			out.list = append(out.list, &node{kind: scalarNode, scalar: unquote(strings.TrimSpace(part)), line: line})
		}
		return out
	}
	return &node{kind: scalarNode, scalar: unquote(v), line: line}
}

func splitFlow(s string) []string {
	var out []string
	var quote rune
	start := 0
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// splitEntry splits "key: value" at the first colon outside quotes.
func splitEntry(s string) (string, string, bool) {
	var quote rune
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ':':
			// YAML requires a space (or end of line) after the mapping colon.
			// Without that rule a scalar such as "8000:8000" or a URL would be
			// misread as a nested mapping.
			if i+1 < len(s) && s[i+1] != ' ' {
				continue
			}
			value := strings.TrimSpace(s[i+1:])
			return strings.TrimSpace(s[:i]), value, true
		}
	}
	return "", "", false
}

func unquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
