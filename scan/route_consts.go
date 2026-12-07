package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// String constants. A route prefix or a topic name is often a constant defined
// in another file (a constants class or module). The route pass reads, once,
// every constant whose value is a plain string that looks like a channel name
// or a path, in the languages' own declaration forms:
//
//	Java      static final String NAME = "x";
//	Kotlin    const val NAME = "x"
//	C#        const string NAME = "x";
//	TS/JS     export const NAME = 'x';   const Topics = { A: 'x' };   enum Topics { A = 'x' }
//	Python    NAME = "x"  (module level or class attribute)
//	Go        const NAME = "x"  (single or in a const block)
//
// A name defined twice with different values resolves to nothing.

var (
	constJavaRe      = regexp.MustCompile(`(?:static\s+final|final\s+static)\s+String\s+(\w+)\s*=\s*"([^"\\\n]*)"`)
	constKotlinRe    = regexp.MustCompile(`const\s+val\s+(\w+)\s*(?::\s*String)?\s*=\s*"([^"\\\n]*)"`)
	constCSRe        = regexp.MustCompile(`const\s+string\s+(\w+)\s*=\s*"([^"\\\n]*)"`)
	constTSRe        = regexp.MustCompile("(?m)^[ \\t]*(?:export\\s+)?(?:declare\\s+)?const\\s+(\\w+)\\s*(?::\\s*[\\w<>\\[\\]|. ]+)?=\\s*['\"`]([^'\"`\\\\$\\n]*)['\"`]")
	constTSObjRe     = regexp.MustCompile(`(?m)^[ \t]*(?:export\s+)?(?:declare\s+)?(?:const|enum)\s+(\w+)\s*(?::[^={\n]+)?(?:=\s*)?\{`)
	constTSMember    = regexp.MustCompile("(\\w+|['\"][\\w.\\-]+['\"])\\s*[:=]\\s*['\"`]([^'\"`\\\\$\\n]*)['\"`]")
	constPyRe        = regexp.MustCompile(`(?m)^([ \t]*)([A-Za-z_]\w*)\s*(?::\s*[\w\[\]., ]+)?=\s*["']([^"'\\\n]*)["']`)
	constGoRe        = regexp.MustCompile("(?m)^[ \\t]*(?:const\\s+)?(\\w+)\\s*(?:string\\s*)?=\\s*[\"`]([^\"`\\\\\\n]*)[\"`]")
	constGoBlock     = regexp.MustCompile(`(?ms)^const\s*\((.*?)^\)`)
	routeClassDeclRe = regexp.MustCompile(`\b(?:class|interface|object|enum|struct|record)\s+(\w+)`)
	pyClassRe        = regexp.MustCompile(`(?m)^class\s+(\w+)`)
	constNameRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-/:+#*>]{1,119}$`)
)

// constWanted keeps a value that is a plain channel name or a path.
func constWanted(v string) bool {
	if v == "" || len(v) > 120 {
		return false
	}
	return strings.HasPrefix(v, "/") || constNameRe.MatchString(v)
}

func (c *routeCtx) addConst(f routeScanFile, off int, class, name, value string) {
	if !constWanted(value) {
		return
	}
	s := siteAt(f, off)
	c.consts = append(c.consts, graph.StringConst{Name: name, Class: class, Value: value, File: f.path, Line: s.Line, Text: s.Text})
	c.constIdx = nil
}

// classAt returns the class declared nearest above off.
func classAt(src string, decls [][]int, off int) string {
	class := ""
	for _, d := range decls {
		if d[0] > off {
			break
		}
		class = src[d[2]:d[3]]
	}
	return class
}

// scanConsts reads the string constants of one file.
func (c *routeCtx) scanConsts(f routeScanFile) {
	switch strings.ToLower(path.Ext(f.path)) {
	case ".java", ".kt", ".kts", ".cs", ".scala", ".groovy":
		if !strings.Contains(f.src, "String") && !strings.Contains(f.src, "string") && !strings.Contains(f.src, "const") {
			return
		}
		decls := routeClassDeclRe.FindAllStringSubmatchIndex(f.src, -1)
		for _, re := range []*regexp.Regexp{constJavaRe, constKotlinRe, constCSRe} {
			for _, m := range re.FindAllStringSubmatchIndex(f.src, -1) {
				c.addConst(f, m[0], classAt(f.src, decls, m[0]), f.src[m[2]:m[3]], f.src[m[4]:m[5]])
			}
		}
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		if !strings.Contains(f.src, "const") && !strings.Contains(f.src, "enum") {
			return
		}
		for _, m := range constTSRe.FindAllStringSubmatchIndex(f.src, -1) {
			c.addConst(f, m[0], "", f.src[m[2]:m[3]], f.src[m[4]:m[5]])
		}
		for _, m := range constTSObjRe.FindAllStringSubmatchIndex(f.src, -1) {
			owner := f.src[m[2]:m[3]]
			start := m[1]
			body := f.src[start:matchBrace(f.src, start-1)]
			for _, mm := range constTSMember.FindAllStringSubmatchIndex(body, -1) {
				name := strings.Trim(body[mm[2]:mm[3]], `'"`)
				c.addConst(f, start+mm[0], owner, name, body[mm[4]:mm[5]])
			}
		}
	case ".py":
		decls := pyClassRe.FindAllStringSubmatchIndex(f.src, -1)
		for _, m := range constPyRe.FindAllStringSubmatchIndex(f.src, -1) {
			class := ""
			if m[3]-m[2] > 0 { // indented: a class attribute
				class = classAt(f.src, decls, m[0])
			}
			c.addConst(f, m[0], class, f.src[m[4]:m[5]], f.src[m[6]:m[7]])
		}
	case ".go":
		if !strings.Contains(f.src, "const") {
			return
		}
		for _, m := range constGoBlock.FindAllStringSubmatchIndex(f.src, -1) {
			body := f.src[m[2]:m[3]]
			for _, mm := range constGoRe.FindAllStringSubmatchIndex(body, -1) {
				c.addConst(f, m[2]+mm[0], "", body[mm[2]:mm[3]], body[mm[4]:mm[5]])
			}
		}
		for _, m := range constGoSingle.FindAllStringSubmatchIndex(f.src, -1) {
			c.addConst(f, m[0], "", f.src[m[2]:m[3]], f.src[m[4]:m[5]])
		}
	}
}

// constsNamed lists the constants called name.
func (c *routeCtx) constsNamed(name string) []graph.StringConst {
	if c.constIdx == nil {
		c.constIdx = map[string][]graph.StringConst{}
		for _, k := range c.consts {
			c.constIdx[k.Name] = append(c.constIdx[k.Name], k)
		}
	}
	return c.constIdx[name]
}

// constGoSingle is a one-line Go `const Name = "value"`.
var constGoSingle = regexp.MustCompile("(?m)^const\\s+(\\w+)\\s*(?:string\\s*)?=\\s*[\"`]([^\"`\\\\\\n]*)[\"`]")
