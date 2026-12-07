package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// JAX-RS resource classes. The class-level @Path is a prefix of every route of
// the class, and a method with @Path but no HTTP verb is a sub-resource
// locator: the class it returns holds the verbs (@GET, @POST) and its routes are
// the locator's path plus its own. A model that reads the resource class loses
// the first or invents an any-method endpoint for the second, and the
// sub-resource file shows no path at all. This pass reads the annotations and
//
//   - adds the class @Path as a prefix of the resource's file (graph.RouteLayerClass),
//   - composes the endpoints of every sub-resource from the locator chain,
//   - drops the model's fact for a locator (it is no route).

type jaxAnnot struct {
	name string
	arg  string // text between the parentheses, "" when none
	off  int
}

type jaxMethod struct {
	name    string
	ret     string
	verb    string // GET, POST, ...; "" for a locator
	path    string
	hasPath bool
	verbAt  graph.PrefixSite // the verb annotation line
	pathAt  graph.PrefixSite // the @Path annotation line, or the signature line
	lineTo  int              // last line of the method's header
	lineTop int              // first annotation line of the method
}

type jaxClass struct {
	name    string
	file    string
	path    string
	hasPath bool
	site    graph.PrefixSite
	methods []jaxMethod
}

var (
	jaxVerbs   = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "PATCH": true, "HEAD": true, "OPTIONS": true}
	jaxStrLit  = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	jaxIdentRe = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
)

// member is a declaration of a class body (or of a file) split at its top level.
type member struct {
	hdrFrom, hdrTo   int // the text before the body or the terminating ';'
	bodyFrom, bodyTo int // inside the braces; -1 when the member ends at ';'
}

// splitMembers splits src[from:to] into top-level members. Strings, character
// literals and nested parentheses never end a member.
func splitMembers(src string, from, to int) []member {
	var out []member
	start := from
	paren := 0
	for i := from; i < to; i++ {
		switch ch := src[i]; ch {
		case '"':
			i = skipString(src, i, to)
		case '\'':
			if j := skipChar(src, i, to); j > i {
				i = j
			}
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case ';':
			if paren == 0 {
				out = append(out, member{hdrFrom: start, hdrTo: i, bodyFrom: -1, bodyTo: -1})
				start = i + 1
			}
		case '{':
			if paren > 0 {
				continue
			}
			end := matchBraceStr(src, i, to)
			out = append(out, member{hdrFrom: start, hdrTo: i, bodyFrom: i + 1, bodyTo: end})
			i = end
			start = end + 1
		}
	}
	return out
}

// skipString returns the offset of the quote closing the string opened at i.
func skipString(src string, i, to int) int {
	if strings.HasPrefix(src[i:], `"""`) {
		if j := strings.Index(src[i+3:to], `"""`); j >= 0 {
			return i + 3 + j + 2
		}
		return to
	}
	for j := i + 1; j < to; j++ {
		switch src[j] {
		case '\\':
			j++
		case '"':
			return j
		case '\n':
			return j
		}
	}
	return to
}

func skipChar(src string, i, to int) int {
	if i+2 < to && src[i+1] != '\\' && src[i+2] == '\'' {
		return i + 2
	}
	if i+3 < to && src[i+1] == '\\' && src[i+3] == '\'' {
		return i + 3
	}
	return i
}

// matchBraceStr is matchBrace that does not count braces inside strings.
func matchBraceStr(src string, open, to int) int {
	depth := 0
	for i := open; i < to; i++ {
		switch src[i] {
		case '"':
			i = skipString(src, i, to)
		case '\'':
			if j := skipChar(src, i, to); j > i {
				i = j
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return to
}

// annotationsOf lists the annotations of a header that stand outside any
// parentheses, and returns the header with them blanked out.
func annotationsOf(src string, from, to int) ([]jaxAnnot, string) {
	var out []jaxAnnot
	buf := []byte(src[from:to])
	paren := 0
	for i := 0; i < len(buf); i++ {
		switch buf[i] {
		case '"':
			i = skipString(string(buf), i, len(buf))
			continue
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '@':
			if paren != 0 || i+1 >= len(buf) || !isIdentStart(buf[i+1]) {
				continue
			}
			j := i + 1
			for j < len(buf) && (isIdentPart(buf[j]) || buf[j] == '.') {
				j++
			}
			name := string(buf[i+1 : j])
			if k := strings.LastIndexByte(name, '.'); k >= 0 {
				name = name[k+1:]
			}
			a := jaxAnnot{name: name, off: from + i}
			k := j
			for k < len(buf) && (buf[k] == ' ' || buf[k] == '\t' || buf[k] == '\n' || buf[k] == '\r') {
				k++
			}
			end := j
			if k < len(buf) && buf[k] == '(' {
				depth, m := 0, k
				for ; m < len(buf); m++ {
					if buf[m] == '"' {
						m = skipString(string(buf), m, len(buf))
						continue
					}
					if buf[m] == '(' {
						depth++
					} else if buf[m] == ')' {
						depth--
						if depth == 0 {
							break
						}
					}
				}
				if m < len(buf) {
					a.arg = string(buf[k+1 : m])
					end = m + 1
				}
			}
			out = append(out, a)
			for x := i; x < end && x < len(buf); x++ {
				if buf[x] != '\n' {
					buf[x] = ' '
				}
			}
			i = end - 1
		}
	}
	return out, string(buf)
}

func isIdentStart(b byte) bool {
	return b == '_' || b == '$' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
func isIdentPart(b byte) bool { return isIdentStart(b) || b >= '0' && b <= '9' }

// pathArg reads the path an annotation argument states: the first string literal.
func pathArg(arg string) (string, bool) {
	m := jaxStrLit.FindStringSubmatch(arg)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// signatureOf finds the method name and return type in a blanked header.
func signatureOf(hdr string) (name, ret string, ok bool) {
	open := -1
	for i := 0; i < len(hdr); i++ {
		if hdr[i] == '=' {
			return "", "", false // a field
		}
		if hdr[i] == '(' {
			open = i
			break
		}
	}
	if open < 0 {
		return "", "", false
	}
	before := jaxIdentRe.FindAllString(hdr[:open], -1)
	if len(before) == 0 {
		return "", "", false
	}
	name = before[len(before)-1]
	if len(before) >= 2 {
		ret = before[len(before)-2]
		switch ret {
		case "public", "protected", "private", "static", "final", "fun", "suspend", "override", "open", "abstract", "synchronized":
			ret = ""
		}
	}
	return name, ret, true
}

// kotlinReturn reads `): Type` after the parameter list of a Kotlin function.
func kotlinReturn(src string, hdrTo int, hdr string) string {
	if !strings.Contains(hdr, "fun ") {
		return ""
	}
	depth, i := 0, strings.IndexByte(hdr, '(')
	for ; i >= 0 && i < len(hdr); i++ {
		if hdr[i] == '(' {
			depth++
		} else if hdr[i] == ')' {
			depth--
			if depth == 0 {
				break
			}
		}
	}
	if i < 0 || i >= len(hdr)-1 {
		return ""
	}
	rest := strings.TrimSpace(hdr[i+1:])
	if strings.HasPrefix(rest, ":") {
		if ids := jaxIdentRe.FindString(strings.TrimSpace(rest[1:])); ids != "" {
			return ids
		}
	}
	return ""
}

// scanJaxrsSource reads the resource classes of one file.
func (c *routeCtx) scanJaxrsSource(f routeScanFile) {
	if !strings.Contains(f.src, "ws.rs") {
		return
	}
	for _, m := range splitMembers(f.src, 0, len(f.src)) {
		if m.bodyFrom < 0 {
			continue
		}
		annots, hdr := annotationsOf(f.src, m.hdrFrom, m.hdrTo)
		cm := classHeadRe.FindStringSubmatch(hdr)
		if cm == nil {
			continue
		}
		cl := jaxClass{name: cm[2], file: f.path}
		for _, a := range annots {
			if a.name == "Path" {
				if v, ok := pathArg(a.arg); ok {
					cl.path, cl.hasPath, cl.site = v, true, siteAt(f, a.off)
				}
			}
		}
		for _, mm := range splitMembers(f.src, m.bodyFrom, m.bodyTo) {
			if mm.bodyFrom < 0 && !strings.Contains(f.src[mm.hdrFrom:mm.hdrTo], "(") {
				continue // a field
			}
			cl.methods = append(cl.methods, jaxMethodOf(f, mm)...)
		}
		c.jaxrs.classes = append(c.jaxrs.classes, cl)
	}
}

func jaxMethodOf(f routeScanFile, mm member) []jaxMethod {
	annots, hdr := annotationsOf(f.src, mm.hdrFrom, mm.hdrTo)
	if len(annots) == 0 {
		return nil
	}
	name, ret, ok := signatureOf(hdr)
	if !ok {
		return nil
	}
	if r := kotlinReturn(f.src, mm.hdrTo, hdr); r != "" {
		ret = r
	}
	jm := jaxMethod{name: name, ret: ret}
	top := annots[0].off
	for _, a := range annots {
		switch {
		case jaxVerbs[a.name] && jm.verb == "":
			jm.verb, jm.verbAt = a.name, siteAt(f, a.off)
		case a.name == "Path":
			if v, ok := pathArg(a.arg); ok {
				jm.path, jm.hasPath, jm.pathAt = v, true, siteAt(f, a.off)
			}
		}
		if a.off < top {
			top = a.off
		}
	}
	if jm.verb == "" && !jm.hasPath {
		return nil
	}
	jm.lineTop = siteAt(f, top).Line
	jm.lineTo = siteAt(f, mm.hdrTo).Line
	return []jaxMethod{jm}
}

// resolveJaxrsResources turns the classes read into prefixes, composed
// endpoints and drops. Runs after the application paths are known.
func (c *routeCtx) resolveJaxrsResources() {
	byName := map[string][]*jaxClass{}
	for i := range c.jaxrs.classes {
		cl := &c.jaxrs.classes[i]
		byName[cl.name] = append(byName[cl.name], cl)
	}
	perFile := map[string]int{}
	for _, cl := range c.jaxrs.classes {
		if cl.hasPath {
			perFile[cl.file]++
		}
	}
	for i := range c.jaxrs.classes {
		cl := &c.jaxrs.classes[i]
		if !cl.hasPath {
			continue
		}
		if perFile[cl.file] > 1 {
			c.note("jaxrs", cl.file, "the file declares several @Path classes; the class path cannot be pinned to the routes")
			continue
		}
		c.t.AddRoutePrefix(graph.RoutePrefix{Framework: "jaxrs-class", Layer: graph.RouteLayerClass,
			Files: []string{cl.file}, Prefix: cl.path, Sites: []graph.PrefixSite{cl.site}})
		for _, m := range cl.methods {
			if m.verb == "" { // a sub-resource locator is no route
				c.dropLocator(cl, m)
			}
		}
		for _, m := range cl.methods {
			if m.verb == "" {
				c.expandLocator(cl, m, cl.path, []graph.PrefixSite{cl.site}, byName, 0)
			}
		}
	}
}

func (c *routeCtx) dropLocator(cl *jaxClass, m jaxMethod) {
	c.t.AddRouteDrop(graph.RouteDrop{File: cl.file, LineFrom: m.lineTop, LineTo: m.lineTo,
		Reason: "sub-resource locator " + cl.name + "." + m.name})
	c.t.AddRouteDrop(graph.RouteDrop{File: cl.file, Method: "ANY", Paths: []string{m.path, joinPath(cl.path, m.path)},
		Reason: "sub-resource locator " + cl.name + "." + m.name})
}

// expandLocator composes the routes of the class a locator returns.
func (c *routeCtx) expandLocator(from *jaxClass, loc jaxMethod, above string, sites []graph.PrefixSite, byName map[string][]*jaxClass, depth int) {
	if depth > 4 || loc.ret == "" {
		return
	}
	targets := byName[loc.ret]
	if len(targets) != 1 {
		return
	}
	t := targets[0]
	if t.hasPath {
		c.note("jaxrs", t.file, "the class "+t.name+" is a root resource and a sub-resource; its sub-resource routes are not composed")
		return
	}
	here := joinPath(above, loc.path)
	locSites := append(append([]graph.PrefixSite{}, sites...), loc.pathAt)
	for _, m := range t.methods {
		if m.verb == "" {
			c.dropLocator(t, m)
			c.expandLocator(t, m, here, locSites, byName, depth+1)
			continue
		}
		c.t.AddRouteEndpoint(graph.RouteEndpoint{File: t.file, Line: m.verbAt.Line, Method: m.verb,
			Path: joinPath(here, m.path), Text: m.verbAt.Text,
			Note:  "JAX-RS sub-resource " + t.name + " reached by locator " + from.name + "." + loc.name,
			Sites: locSites})
	}
}

// joinPath joins two path pieces.
func joinPath(a, b string) string {
	return "/" + strings.Join(append(splitSegments(a), splitSegments(b)...), "/")
}

func splitSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
