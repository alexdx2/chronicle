package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// Terraform deploy documents (spec W7 B5): the container definitions of a task, as the
// jsonencode(...) of a list of objects with an image and an environment list. A value may be a
// literal, a variable (its default, and the value an environment's .tfvars gives it) or an
// interpolation of attributes of resources of the stack.

type tfFile struct {
	path string
	raw  string
	src  string // comments blanked, same offsets
}

type tfStack struct {
	files    []*tfFile
	vars     map[string]tfVal            // variable default
	locals   map[string]tfVal            // locals with a literal value
	tfvars   map[string]map[string]tfVal // environment -> variable -> value
	resource map[string]map[string]string
}

type tfVal struct {
	val  string
	site graph.PrefixSite
}

var (
	tfBlockRe   = regexp.MustCompile(`(?m)^\s*(variable|locals|resource)\b[ \t]*(?:"([^"]+)")?[ \t]*(?:"([^"]+)")?[ \t]*\{`)
	tfStringRe  = regexp.MustCompile(`^"((?:[^"\\]|\\.)*)"$`)
	tfVarLineRe = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*"((?:[^"\\]|\\.)*)"[ \t]*$`)
	tfRefRe     = regexp.MustCompile(`\$\{([^}]*)\}`)
)

func collectTerraformBindings(c *bindCollector, files []string) {
	lx := lexicon.Default()
	st := &tfStack{vars: map[string]tfVal{}, locals: map[string]tfVal{}, tfvars: map[string]map[string]tfVal{}, resource: map[string]map[string]string{}}
	for _, p := range files {
		body, ok := readSmall(c.root, p)
		if !ok {
			continue
		}
		f := &tfFile{path: p, raw: string(body), src: string(maskedOrRaw(p, body))}
		if lx.DeployWord("var_files", strings.ToLower(path.Ext(p))) {
			env := tfvarsEnv(path.Base(p))
			for _, m := range tfVarLineRe.FindAllStringSubmatchIndex(f.src, -1) {
				if st.tfvars[env] == nil {
					st.tfvars[env] = map[string]tfVal{}
				}
				st.tfvars[env][f.src[m[2]:m[3]]] = tfVal{f.src[m[4]:m[5]], siteAtOffset(f, m[0]+strings.IndexAny(f.src[m[0]:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_"))}
			}
			continue
		}
		st.files = append(st.files, f)
		st.readBlocks(f)
	}
	for _, f := range st.files {
		st.readContainers(c, f)
	}
}

func siteAtOffset(f *tfFile, off int) graph.PrefixSite {
	return siteAt(routeScanFile{path: f.path, raw: f.raw}, off)
}

// tfMatch returns the offset after the brace that closes the one at open, skipping strings.
func tfMatch(s string, open int) int {
	oc := s[open]
	cc := map[byte]byte{'{': '}', '[': ']', '(': ')'}[oc]
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = skipTFString(s, i)
		case oc:
			depth++
		case cc:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// skipTFString returns the index of the closing quote of the string that opens at i; an
// interpolation ${...} inside it may hold strings of its own.
func skipTFString(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j
		case '$':
			if j+1 < len(s) && s[j+1] == '{' {
				depth := 0
				for k := j + 1; k < len(s); k++ {
					if s[k] == '"' {
						k = skipTFString(s, k)
					} else if s[k] == '{' {
						depth++
					} else if s[k] == '}' {
						depth--
						if depth == 0 {
							j = k
							break
						}
					}
				}
			}
		}
	}
	return len(s) - 1
}

type tfAttr struct {
	name string
	expr string
	off  int // offset of the attribute name in the text
}

var tfAttrRe = regexp.MustCompile(`^[ \t,]*([A-Za-z_][A-Za-z0-9_-]*)[ \t]*=[ \t]*`)

// attrs lists the attributes at the top level of body (the text between the braces of an object
// or a block): name = expr, ended by a newline or a comma outside any bracket or string.
func tfAttrs(body string, base int) []tfAttr {
	var out []tfAttr
	i := 0
	for i < len(body) {
		m := tfAttrRe.FindStringSubmatchIndex(body[i:])
		if m == nil {
			// skip to the next line or separator
			j := strings.IndexAny(body[i:], "\n,{[(\"")
			if j < 0 {
				break
			}
			switch body[i+j] {
			case '{', '[', '(':
				if e := tfMatch(body, i+j); e > 0 {
					i = e
					continue
				}
			case '"':
				i = skipTFString(body, i+j) + 1
				continue
			}
			i += j + 1
			continue
		}
		nameStart := i + m[2]
		exprStart := i + m[1]
		j := exprStart
		for j < len(body) {
			ch := body[j]
			if ch == '\n' || ch == ',' {
				break
			}
			if ch == '"' {
				j = skipTFString(body, j) + 1
				continue
			}
			if ch == '{' || ch == '[' || ch == '(' {
				if e := tfMatch(body, j); e > 0 {
					j = e
					continue
				}
			}
			j++
		}
		out = append(out, tfAttr{name: body[nameStart : i+m[3]], expr: strings.TrimSpace(body[exprStart:j]), off: base + nameStart})
		i = j + 1
	}
	return out
}

func (st *tfStack) readBlocks(f *tfFile) {
	for _, m := range tfBlockRe.FindAllStringSubmatchIndex(f.src, -1) {
		kind := f.src[m[2]:m[3]]
		open := m[1] - 1
		end := tfMatch(f.src, open)
		if end < 0 {
			continue
		}
		body := f.src[open+1 : end-1]
		at := tfAttrs(body, open+1)
		g := func(i int) string {
			if m[i] < 0 {
				return ""
			}
			return f.src[m[i]:m[i+1]]
		}
		switch kind {
		case "variable":
			for _, a := range at {
				if a.name == "default" {
					if s := tfStringRe.FindStringSubmatch(a.expr); s != nil {
						st.vars[g(4)] = tfVal{s[1], siteAtOffset(f, a.off)}
					}
				}
			}
		case "locals":
			for _, a := range at {
				if s := tfStringRe.FindStringSubmatch(a.expr); s != nil {
					st.locals[a.name] = tfVal{s[1], siteAtOffset(f, a.off)}
				}
			}
		case "resource":
			key := g(4) + "." + g(6)
			attrs := map[string]string{}
			for _, a := range at {
				if s := tfStringRe.FindStringSubmatch(a.expr); s != nil {
					attrs[a.name] = s[1]
				}
			}
			st.resource[key] = attrs
		}
	}
}

// eval reads an expression: a string with interpolations, var.x, local.x, or nothing it can fill in.
func (st *tfStack) eval(expr, env string) (string, bool) {
	expr = strings.TrimSpace(expr)
	if s := tfStringRe.FindStringSubmatch(expr); s != nil {
		out := tfRefRe.ReplaceAllStringFunc(s[1], func(m string) string {
			if v, ok := st.evalRef(m[2:len(m)-1], env); ok {
				return v
			}
			return m
		})
		return out, true
	}
	return st.evalRef(expr, env)
}

func (st *tfStack) evalRef(ref, env string) (string, bool) {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "var."):
		name := ref[4:]
		if v, ok := st.tfvars[env][name]; ok && env != "base" {
			return v.val, true
		}
		if v, ok := st.tfvars["base"][name]; ok {
			return v.val, true
		}
		if v, ok := st.vars[name]; ok {
			return v.val, true
		}
	case strings.HasPrefix(ref, "local."):
		if v, ok := st.locals[ref[6:]]; ok {
			return v.val, true
		}
	default:
		parts := strings.Split(ref, ".")
		if len(parts) == 3 && lexicon.Default().DeployWord("resource_name_attrs", parts[2]) {
			if a, ok := st.resource[parts[0]+"."+parts[1]]; ok {
				if v, ok := a[parts[2]]; ok {
					return v, true
				}
			}
		}
	}
	return "", false
}

func (st *tfStack) readContainers(c *bindCollector, f *tfFile) {
	lx := lexicon.Default()
	for _, blk := range lx.DeployEnvForms.ContainerBlocks {
		from := 0
		for {
			i := strings.Index(f.src[from:], blk)
			if i < 0 {
				break
			}
			i += from
			from = i + len(blk)
			j := strings.Index(f.src[from:], "(")
			if j < 0 || strings.TrimSpace(f.src[from:from+j]) == "" || !strings.HasPrefix(strings.TrimLeft(f.src[from:], " \t="), "jsonencode") {
				continue
			}
			open := from + j
			end := tfMatch(f.src, open)
			if end < 0 {
				continue
			}
			list := strings.Index(f.src[open:end], "[")
			if list < 0 {
				continue
			}
			list += open
			le := tfMatch(f.src, list)
			if le < 0 {
				continue
			}
			for k := list + 1; k < le; {
				ob := strings.IndexByte(f.src[k:le], '{')
				if ob < 0 {
					break
				}
				ob += k
				oe := tfMatch(f.src, ob)
				if oe < 0 {
					break
				}
				st.readContainer(c, f, ob+1, oe-1)
				k = oe
			}
			from = end
		}
	}
}

func (st *tfStack) readContainer(c *bindCollector, f *tfFile, start, end int) {
	lx := lexicon.Default()
	at := tfAttrs(f.src[start:end], start)
	var unit string
	var usite graph.PrefixSite
	var env []tfAttr
	for _, a := range at {
		switch {
		case lx.DeployWord("container_image_keys", a.name):
			if v, ok := st.eval(a.expr, "base"); ok {
				if u := imageUnit(v); u != "" {
					unit, usite = u, siteAtOffset(f, a.off)
				}
			}
		case lx.DeployWord("container_env_keys", a.name):
			env = append(env, a)
		case a.name == "name" && unit == "":
			if s := tfStringRe.FindStringSubmatch(a.expr); s != nil {
				unit, usite = strings.ToLower(s[1]), siteAtOffset(f, a.off)
			}
		}
	}
	if unit == "" {
		return
	}
	for _, ea := range env {
		lo := strings.IndexByte(ea.expr, '[')
		if lo < 0 {
			continue
		}
		listOff := ea.off + strings.Index(f.src[ea.off:], ea.expr) + lo
		le := tfMatch(f.src, listOff)
		if le < 0 {
			continue
		}
		for k := listOff + 1; k < le; {
			ob := strings.IndexByte(f.src[k:le], '{')
			if ob < 0 {
				break
			}
			ob += k
			oe := tfMatch(f.src, ob)
			if oe < 0 {
				break
			}
			var name string
			var val tfAttr
			for _, a := range tfAttrs(f.src[ob+1:oe-1], ob+1) {
				switch {
				case lx.DeployWord("entry_name_keys", a.name):
					if s := tfStringRe.FindStringSubmatch(a.expr); s != nil {
						name = s[1]
					}
				case lx.DeployWord("entry_value_keys", a.name):
					val = a
				}
			}
			if name != "" && val.name != "" {
				st.bind(c, f, unit, usite, name, val)
			}
			k = oe
		}
	}
}

// bind records the binding of one variable: its base value, and the value each environment's
// variable file gives the variable the value reads.
func (st *tfStack) bind(c *bindCollector, f *tfFile, unit string, usite graph.PrefixSite, name string, val tfAttr) {
	site := siteAtOffset(f, val.off)
	envs := []string{"base"}
	if strings.HasPrefix(strings.TrimSpace(val.expr), "var.") {
		for _, env := range sortedMapKeys(st.tfvars) {
			if env != "base" {
				if _, ok := st.tfvars[env][strings.TrimPrefix(strings.TrimSpace(val.expr), "var.")]; ok {
					envs = append(envs, env)
				}
			}
		}
	}
	for _, env := range envs {
		resolved, ok := st.eval(val.expr, env)
		if !ok {
			continue
		}
		target, isAddr := bindingTarget(name, resolved)
		if !isAddr {
			continue
		}
		written := strings.TrimSpace(val.expr)
		if s := tfStringRe.FindStringSubmatch(written); s != nil {
			written = s[1]
		}
		bsite := site
		if env != "base" {
			bsite = st.tfvars[env][strings.TrimPrefix(strings.TrimSpace(val.expr), "var.")].site
			written = st.tfvars[env][strings.TrimPrefix(strings.TrimSpace(val.expr), "var.")].val
		}
		c.add(graph.EnvBinding{Unit: unit, UnitSite: usite, Var: name, Value: written, Resolved: resolved, Site: bsite, Env: env, Target: target})
	}
}

// maskedOrRaw is the file with its comments blanked (newlines kept).
func maskedOrRaw(p string, body []byte) []byte {
	if f := lexis.ScanLex(p, body, nil); f.Known() {
		return f.Masked()
	}
	return body
}

// tfvarsEnv: the environment a variable file states is its name (prod.tfvars); terraform.tfvars
// and *.auto.tfvars state the base.
func tfvarsEnv(base string) string {
	stem := strings.TrimSuffix(strings.ToLower(base), path.Ext(base))
	stem = strings.TrimSuffix(stem, ".auto")
	if stem == "" || lexicon.Default().DeployWord("env_ignore_words", stem) {
		return "base"
	}
	return stem
}
