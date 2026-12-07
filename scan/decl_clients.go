package scan

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// Declarative HTTP clients: an interface whose route-annotated methods are the
// calls (OpenFeign @FeignClient, Spring @HttpExchange, Retrofit @GET, Refit
// [Get]). The annotation line is the call site; the path is the class-level
// prefix plus the method path; the base is the annotation's address, or the
// registration that builds the client (Retrofit.Builder().baseUrl(..).create(X),
// HttpServiceProxyFactory.createClient(X), AddRefitClient<X>()).
// Generated code is out of scope: the call site is the app code that uses it.

const maxDeclClientBytes = 262144

var (
	declInterfaceRe = regexp.MustCompile(`(?m)\binterface\s+(\w+)`)
	declStmtEndRe   = regexp.MustCompile(`[};]\s*\n`)
	// route annotations of a method: Spring MVC (Feign), Spring exchange, Retrofit
	declMethodAnnoRe = regexp.MustCompile(`@(GetMapping|PostMapping|PutMapping|DeleteMapping|PatchMapping|RequestMapping|GetExchange|PostExchange|PutExchange|DeleteExchange|PatchExchange|HttpExchange|GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS|HTTP)\b`)
	declStringRe     = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	declNamedStrRe   = func(name string) *regexp.Regexp {
		return regexp.MustCompile(`\b` + name + `\s*=\s*(?:\{\s*)?"((?:[^"\\]|\\.)*)"`)
	}
	declHTTPMethodRe = regexp.MustCompile(`\bmethod\s*=\s*(?:\[|\{)?\s*(?:RequestMethod\.|HttpMethod\.)?"?([A-Za-z]+)"?`)
	declRegCreateRe  = regexp.MustCompile(`\.(?:create|createClient)\s*\(\s*(\w+)\s*(?:::\s*class\.java|\.class)\s*\)|\.(?:create|createClient)\s*<\s*(\w+)\s*>\s*\(`)
	declBaseURLRe    = regexp.MustCompile(`\bbaseUrl\s*\(`)
	declValueRe      = regexp.MustCompile(`@Value\s*\(\s*"(\$\{[^}"]+\})"\s*\)\s*(?:private\s+|final\s+|val\s+|var\s+|lateinit\s+)*(?:String\s+|\w+\s*:\s*String\s*)?(\w+)`)
	declValueCtorRe  = regexp.MustCompile(`@Value\s*\(\s*"(\$\{[^}"]+\})"\s*\)\s*(?:final\s+)?(?:val\s+|var\s+)?(?:String\s+(\w+)|(\w+)\s*:\s*String)`)
	// Refit
	declRefitAnnoRe  = regexp.MustCompile(`\[\s*(Get|Post|Put|Delete|Patch|Head|Options)\s*(?:\(\s*"((?:[^"\\]|\\.)*)"[^)\]]*\))?\s*\]`)
	declRefitIfaceRe = regexp.MustCompile(`\binterface\s+(I\w+)`)
)

// collectDeclaredClients reads the JVM and C# sources among files.
func collectDeclaredClients(t *graph.ConfigHosts, root string, files []string) {
	for _, p := range files {
		if graph.IsNonCallSiteFile(p) {
			continue
		}
		switch strings.ToLower(path.Ext(p)) {
		case ".java", ".kt":
			raw, ok := readSmall(root, p)
			if !ok || len(raw) > maxDeclClientBytes {
				continue
			}
			src := string(srccomment.Strip(p, raw))
			if strings.Contains(src, "interface") {
				declJVMInterfaces(t, p, src)
			}
			if strings.Contains(src, ".create") {
				declJVMRegistrations(t, p, src)
			}
		case ".cs":
			raw, ok := readSmall(root, p)
			if !ok || len(raw) > maxDeclClientBytes {
				continue
			}
			src := string(srccomment.Strip(p, raw))
			if strings.Contains(src, "Refit") {
				declRefitInterfaces(t, p, src)
			}
		}
	}
}

func lineOfOffset(src string, off int) int { return strings.Count(src[:off], "\n") + 1 }

// lineTextAt is the trimmed text of the line holding offset off.
func lineTextAt(src string, off int) string {
	s := strings.LastIndex(src[:off], "\n") + 1
	e := strings.Index(src[off:], "\n")
	if e < 0 {
		e = len(src) - off
	}
	return strings.TrimSpace(src[s : off+e])
}

// annoArgs is the text between the parentheses of the annotation that starts
// at src[off:] (after its name), "" when it has none.
func annoArgs(src string, off int) (args string, end int) {
	i := off
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i >= len(src) || src[i] != '(' {
		return "", off
	}
	a := balancedArg(src[i+1:])
	return a, i + 1 + len(a) + 1
}

// annoPath is the route an annotation names: path= / value= / url=, or the
// first string literal.
func annoPath(args string) string {
	for _, k := range []string{"path", "value", "url"} {
		if m := declNamedStrRe(k).FindStringSubmatch(args); m != nil {
			return m[1]
		}
	}
	if m := declStringRe.FindStringSubmatch(args); m != nil && !strings.Contains(args[:strings.Index(args, m[0])], "=") {
		return m[1]
	}
	return ""
}

func joinRoute(prefix, p string) string {
	if prefix == "" {
		return p
	}
	if p == "" {
		return prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(p, "/")
}

// declJVMInterfaces reads every interface of a Java/Kotlin file that is an
// OpenFeign, Spring exchange or Retrofit client.
func declJVMInterfaces(t *graph.ConfigHosts, file, src string) {
	for _, m := range declInterfaceRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		open := strings.Index(src[m[1]:], "{")
		if open < 0 {
			continue
		}
		open += m[1]
		end := matchBrace(src, open)
		body := src[open:end]
		// the annotations in front of the interface keyword: back to the end of
		// the previous statement or block (a brace or semicolon ending a line)
		from := m[0] - 1200
		if from < 0 {
			from = 0
		}
		window := src[from:m[0]]
		if ends := declStmtEndRe.FindAllStringIndex(window, -1); len(ends) > 0 {
			window = window[ends[len(ends)-1][1]:]
		}
		preamble := window

		var style, prefix, base string
		switch {
		case strings.Contains(preamble, "@FeignClient"):
			style = "feign"
			i := strings.Index(preamble, "@FeignClient")
			args, _ := annoArgs(preamble, i+len("@FeignClient"))
			name2 := ""
			for _, k := range []string{"name", "value", "contextId"} {
				if mm := declNamedStrRe(k).FindStringSubmatch(args); mm != nil && mm[1] != "" {
					name2 = mm[1]
					break
				}
			}
			if name2 == "" {
				if mm := declStringRe.FindStringSubmatch(args); mm != nil && !strings.Contains(args[:strings.Index(args, mm[0])], "=") {
					name2 = mm[1]
				}
			}
			if mm := declNamedStrRe("url").FindStringSubmatch(args); mm != nil && mm[1] != "" {
				base = mm[1]
			} else if name2 != "" && !strings.Contains(name2, "${") {
				base = "http://" + name2
			} else if name2 != "" {
				base = name2
			}
			if mm := declNamedStrRe("path").FindStringSubmatch(args); mm != nil {
				prefix = mm[1]
			}
			if i := strings.Index(preamble, "@RequestMapping"); i >= 0 {
				a, _ := annoArgs(preamble, i+len("@RequestMapping"))
				prefix = joinRoute(prefix, annoPath(a))
			}
		case strings.Contains(preamble, "@HttpExchange") || declExchangeRe.MatchString(body):
			style = "http_exchange"
			if i := strings.Index(preamble, "@HttpExchange"); i >= 0 {
				a, _ := annoArgs(preamble, i+len("@HttpExchange"))
				prefix = annoPath(a)
			}
		case declRetrofitRe.MatchString(body):
			style = "retrofit"
		default:
			continue
		}
		for _, am := range declMethodAnnoRe.FindAllStringSubmatchIndex(body, -1) {
			anno := body[am[2]:am[3]]
			args, _ := annoArgs(body, am[1])
			var method string
			switch {
			case style == "retrofit":
				method = strings.ToUpper(anno)
				if anno == "HTTP" {
					if mm := declNamedStrRe("method").FindStringSubmatch(args); mm != nil {
						method = strings.ToUpper(mm[1])
					}
				} else if !declRetrofitVerbs[anno] {
					continue
				}
			case strings.HasSuffix(anno, "Mapping") && anno != "RequestMapping":
				if style != "feign" {
					continue
				}
				method = strings.ToUpper(strings.TrimSuffix(anno, "Mapping"))
			case strings.HasSuffix(anno, "Exchange") && anno != "HttpExchange":
				method = strings.ToUpper(strings.TrimSuffix(anno, "Exchange"))
			case anno == "RequestMapping" || anno == "HttpExchange":
				mm := declHTTPMethodRe.FindStringSubmatch(args)
				if mm == nil {
					continue
				}
				method = strings.ToUpper(mm[1])
			default:
				continue
			}
			off := open + am[0]
			p := annoPath(args)
			if style == "retrofit" {
				p = annoRetrofitPath(anno, args)
			}
			t.AddDeclaredCall(graph.DeclaredCall{
				File: file, Line: lineOfOffset(src, off), Class: name, Style: style, Method: method,
				Path: joinRoute(prefix, p), Base: base, Text: lineTextAt(src, off),
			})
		}
	}
}

var (
	declExchangeRe    = regexp.MustCompile(`@(?:Get|Post|Put|Delete|Patch)Exchange\b`)
	declRetrofitRe    = regexp.MustCompile(`@(?:GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\s*\(|@HTTP\s*\(`)
	declRetrofitVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "PATCH": true, "HEAD": true, "OPTIONS": true, "HTTP": true}
)

func annoRetrofitPath(anno, args string) string {
	if anno == "HTTP" {
		if m := declNamedStrRe("path").FindStringSubmatch(args); m != nil {
			return m[1]
		}
		return ""
	}
	if m := declStringRe.FindStringSubmatch(args); m != nil {
		return m[1]
	}
	return ""
}

// declJVMRegistrations binds the interface a Retrofit / HttpServiceProxyFactory
// registration creates to the base address written before it in the same file:
// Retrofit.Builder().baseUrl(X)...create(Api::class.java), builder.baseUrl(X)
// ... factory.createClient(Api.class). An address read through a @Value field
// is that field's placeholder.
func declJVMRegistrations(t *graph.ConfigHosts, file, src string) {
	values := map[string]string{}
	for _, re := range []*regexp.Regexp{declValueRe, declValueCtorRe} {
		for _, m := range re.FindAllStringSubmatch(src, -1) {
			id := m[2]
			if id == "" && len(m) > 3 {
				id = m[3]
			}
			if id != "" {
				values[id] = m[1]
			}
		}
	}
	bases := declBaseURLRe.FindAllStringIndex(src, -1)
	if len(bases) == 0 {
		return
	}
	for _, m := range declRegCreateRe.FindAllStringSubmatchIndex(src, -1) {
		class := ""
		for _, g := range []int{2, 4} {
			if m[g] >= 0 {
				class = src[m[g]:m[g+1]]
			}
		}
		if class == "" {
			continue
		}
		var at = -1
		for _, b := range bases {
			if b[0] < m[0] {
				at = b[1]
			}
		}
		if at < 0 {
			continue
		}
		expr := strings.TrimSpace(balancedArg(src[at:]))
		if expr == "" {
			continue
		}
		bind := graph.ClientBinding{Class: class, File: file}
		switch {
		case len(expr) > 1 && expr[0] == '"':
			if e := strings.IndexByte(expr[1:], '"'); e >= 0 {
				lit := expr[1 : 1+e]
				if strings.HasPrefix(lit, "${") {
					bind.Expr = lit
				} else {
					bind.URL = lit
				}
			}
		case values[expr] != "":
			bind.Expr = values[expr]
		default:
			if kind, k := graph.ClassifyCallBase(expr); (kind == graph.SymEnv || kind == graph.SymConfig) && k != "" {
				bind.Key = k
			}
			bind.Expr = expr
		}
		t.AddClient(bind)
	}
}

// declRefitInterfaces reads a C# file's Refit interfaces: [Get("/x")] methods.
func declRefitInterfaces(t *graph.ConfigHosts, file, src string) {
	for _, m := range declRefitIfaceRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		open := strings.Index(src[m[1]:], "{")
		if open < 0 {
			continue
		}
		open += m[1]
		body := src[open:matchBrace(src, open)]
		for _, am := range declRefitAnnoRe.FindAllStringSubmatchIndex(body, -1) {
			p := ""
			if am[4] >= 0 {
				p = body[am[4]:am[5]]
			}
			off := open + am[0]
			t.AddDeclaredCall(graph.DeclaredCall{
				File: file, Line: lineOfOffset(src, off), Class: name, Style: "refit",
				Method: strings.ToUpper(body[am[2]:am[3]]), Path: p, Text: lineTextAt(src, off),
			})
		}
	}
}
