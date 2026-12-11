package graph

import (
	"regexp"
	"strings"
)

// Keyed tables (spec W8 K3): `bases[key]` where bases is a map, dict or object literal the code
// assigns to a variable or a field. A literal key reads that entry's value (followed by the
// resolver like any definition: a config field, an environment variable); a key that is a
// parameter stays a PartIndex, so a wrapper summary puts the caller's literal in and resolves it
// then; a literal key no entry has is unknown (W8-VAL-NO-ENTRY).

var bareCallsRe = regexp.MustCompile(`^(?:\.[A-Za-z_]\w*[!?]?(?:\(\s*\))?)+$`)

var goMapTypeRe = regexp.MustCompile(`^map\[[^\]]*\][\w.*\[\]]*`)

// tableLiteral reads `{k: v, ...}`, `map[string]string{"k": v}`, `['k' => v]` as its entries.
func tableLiteral(expr string) ([]kv, bool) {
	t := strings.TrimSpace(expr)
	t = strings.TrimSpace(goMapTypeRe.ReplaceAllString(t, ""))
	// a literal sealed by a call without arguments: `{...}.freeze`
	if len(t) > 2 && (t[0] == '{' || t[0] == '[') {
		if k := closeIdx(t); k > 0 && k < len(t)-1 && bareCallsRe.MatchString(t[k+1:]) {
			t = t[:k+1]
		}
	}
	if len(t) < 2 || !(t[0] == '{' && t[len(t)-1] == '}' || t[0] == '[' && t[len(t)-1] == ']') {
		return nil, false
	}
	if closeIdx(t) != len(t)-1 {
		return nil, false
	}
	ps := kvPairs(t)
	return ps, len(ps) > 0
}

// closeIdx is the index of the bracket that closes the one t starts with, -1 when none.
func closeIdx(t string) int {
	depth := 0
	var q byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case q != 0:
			if c == q && t[i-1] != '\\' {
				q = 0
			}
		case c == '"' || c == '\'' || c == '`':
			q = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// tableDefs finds the definitions that hold a table literal for the name chain `x.bases` / `bases`:
// the assignments of the last name in the file (a field set in a constructor, a variable), one hop
// through a plain name (`bases: local`).
func (r *Resolver) tableDefs(c vctx, chain []string) []defRef {
	name := chain[len(chain)-1]
	var defs []defRef
	if len(chain) == 1 {
		if d, fn, _ := r.nameDefs(c, name); fn == nil {
			defs = append(defs, d...)
		}
	}
	if c.f != nil {
		for _, a := range c.f.Assigns {
			if a.Name == name {
				defs = append(defs, defRef{c.file, a.Expr, a.Scope, a.Line})
			}
		}
	}
	var out []defRef
	seen := map[string]bool{}
	for _, d := range defs {
		k := d.file + itoa(d.line)
		if seen[k] {
			continue
		}
		seen[k] = true
		if _, ok := tableLiteral(d.expr); ok {
			out = append(out, d)
			continue
		}
		if e := strings.TrimSpace(d.expr); identOnlyRe.MatchString(e) && e != name && c.f != nil {
			for _, a := range c.f.Assigns {
				if a.Name == e {
					if _, ok := tableLiteral(a.Expr); ok && !seen[c.file+itoa(a.Line)] {
						seen[c.file+itoa(a.Line)] = true
						out = append(out, defRef{c.file, a.Expr, a.Scope, a.Line})
					}
				}
			}
		}
	}
	return out
}

// indexTable evaluates chain[key] when chain names a table the code assigns.
func (p *px) indexTable(chain []string, key Value) (Value, bool) {
	r := p.r
	if len(chain) == 0 {
		return Value{}, false
	}
	defs := r.tableDefs(p.c, chain)
	if len(defs) == 0 {
		return Value{}, false
	}
	name := chain[len(chain)-1]
	switch {
	case len(key.Parts) == 1 && key.Parts[0].Kind == PartLit:
		return r.tableEntry(p.c, defs, name, key.Parts[0].Text), true
	case len(key.Parts) == 1 && key.Parts[0].Kind == PartParam:
		d := defs[0]
		return Value{Parts: []Part{{Kind: PartIndex, Text: name, Key: key.Parts[0].Text, Table: PrefixSite{File: d.file, Line: d.line}}},
			Sites: []PrefixSite{{File: d.file, Line: d.line, Text: lineOfFile(r, d.file, d.line)}}}, true
	}
	return Value{}, false
}

func lineOfFile(r *Resolver, file string, line int) string {
	if r.Load == nil {
		return ""
	}
	if f := r.Load(file); f != nil {
		return lineText(f, line)
	}
	return ""
}

// tableEntry reads the value of one literal key out of the table definitions.
func (r *Resolver) tableEntry(c vctx, defs []defRef, name, key string) Value {
	for _, d := range defs {
		ps, _ := tableLiteral(d.expr)
		for _, e := range ps {
			if e.Key != key {
				continue
			}
			dc := r.ctxAt(d.file, 0)
			dc.scope, dc.line, dc.depth = d.scope, d.line, c.depth+1
			v := r.evalText(dc, e.Val, d.file)
			v.Sites = append([]PrefixSite{{File: d.file, Line: d.line, Text: lineText(dc.f, d.line)}}, v.Sites...)
			return v
		}
	}
	r.note(CodeValNoEntry, name+" has no entry for the key \""+key+"\"")
	return unknownValue()
}

// tableEntryAt resolves a PartIndex with the literal a caller passes for its key.
func (r *Resolver) tableEntryAt(pt Part, key string) Value {
	if pt.Fn.File != "" {
		return r.tableFnEntryAt(pt, key)
	}
	c := r.ctxAt(pt.Table.File, pt.Table.Line)
	defs := r.tableDefs(c, []string{pt.Text})
	var at []defRef
	for _, d := range defs {
		if d.file == pt.Table.File && d.line == pt.Table.Line {
			at = append(at, d)
		}
	}
	if len(at) == 0 {
		return unknownValue()
	}
	v := r.tableEntry(c, at, pt.Text, key)
	v.Notes = append(v.Notes, r.notes...)
	r.notes = nil
	return v
}
