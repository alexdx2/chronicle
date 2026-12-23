package graph

import (
	"encoding/json"
	"net"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// The record of a call (address contract v1, role "call"): what the calling
// code says about WHERE it sends a request, kept as fields on the evidence row
// at the call site (the `addr` key of the row's assertion), so that a re-read
// of the file retracts it with the row. A field nobody knows is absent; an
// empty string is a value ("known, and empty").

// callVia is one name the base address of a call is read from.
type callVia struct {
	Name   string // the name another repository would bind: the environment variable or configuration key
	Kind   string // env | config | symbol
	Part   string // base | scheme | host | port
	Symbol string // the expression at the call site, when it differs from Name
}

// callee is the service the name itself names: its words without the words that
// only say "address" (calleeNameFromConfigKey). It is written for the item that
// stands for the base address or its host, whatever the item's kind; for a name
// that could not be traced (kind symbol) the words are those of the symbol's last
// member (`settings.clinicsServiceUrl`: clinicsServiceUrl). "" when the name says
// nothing but "address": the record then has no callee at all.
func (v callVia) callee() string {
	if v.Part != "base" && v.Part != "host" {
		return ""
	}
	name := v.Name
	if v.Kind == "symbol" {
		name = lastMemberOf(name)
	}
	return calleeNameFromConfigKey(name)
}

// lastMemberOf is the last member of a symbol: `settings.clinicsServiceUrl`,
// `cfg?.urls["fleet"]` and `Config.ClinicsUrl` end in clinicsServiceUrl,
// fleet and ClinicsUrl.
func lastMemberOf(sym string) string {
	t := strings.TrimRight(strings.TrimSpace(sym), "]'\"")
	if j := strings.LastIndexAny(t, ".['\""); j >= 0 {
		return t[j+1:]
	}
	return t
}

// addressee is who the call is addressed to, as the code writes it: the literal
// host (no port), else the name of the first via item of part base or host,
// else "" (a call that writes a path only). One reference node stands for one
// addressee, method and path.
func (a callAddr) addressee() string {
	if a.Host != "" {
		return a.Host
	}
	for _, v := range a.Via {
		if (v.Part == "base" || v.Part == "host") && v.Name != "" {
			return v.Name
		}
	}
	return ""
}

// callAddr is the record of one call.
type callAddr struct {
	Method      string
	CodePath    string  // "" = the call site writes no path
	BasePath    *string // nil = unknown; "" = known and empty
	Host        string
	Port        string
	HostPattern string
	Via         []callVia
}

// record is the JSON object written under `addr`.
func (a callAddr) record() map[string]any {
	m := map[string]any{"v": 1, "role": "call"}
	if a.Method != "" {
		m["method"] = a.Method
	}
	if a.CodePath != "" {
		m["code_path"] = a.CodePath
	}
	if a.BasePath != nil {
		m["base_path"] = *a.BasePath
	}
	if a.Host != "" {
		m["host"] = a.Host
	}
	if a.Port != "" {
		m["port"] = a.Port
	}
	if a.HostPattern != "" {
		m["host_pattern"] = a.HostPattern
	}
	if len(a.Via) > 0 {
		vs := make([]map[string]any, 0, len(a.Via))
		for _, v := range a.Via {
			e := map[string]any{"name": v.Name, "kind": v.Kind, "part": v.Part}
			if v.Symbol != "" {
				e["symbol"] = v.Symbol
			}
			if c := v.callee(); c != "" {
				e["callee"] = c
			}
			vs = append(vs, e)
		}
		m["via"] = vs
	}
	return m
}

// callAddrIn is what is in hand where a call's evidence is written.
type callAddrIn struct {
	file, method string
	line         int
	stated       string     // the target as the fact stated it
	target       string     // the target after the config pass (an address with its host, or a path)
	tgt          httpTarget // what the config pass made of it
	unbound      *unboundCall
}

// buildCallAddr is THE function that makes the record of a call: every
// evidence row at a call site takes its record from here.
func (g *Graph) buildCallAddr(in callAddrIn) callAddr {
	a := callAddr{Method: strings.ToUpper(strings.TrimSpace(in.method))}
	if u := in.unbound; u != nil {
		a.CodePath = recordPath(u.path)
		a.Port = u.port
		a.Via = g.unboundVia(in.file, in.line, u)
		return a
	}
	if in.tgt.pathOnly {
		a.CodePath = recordPath(extractPathFromURL(in.target))
		return a
	}
	addr := callAddressOf(in.target)
	full := recordPath(extractPathFromURL(in.target))
	if in.tgt.hostPattern != "" {
		a.HostPattern = in.tgt.hostPattern
		a.CodePath = full
		a.Via = g.entryVia(in)
		return a
	}
	if addr.env != "" {
		// the variable's name stands for the host and nothing binds its value
		a.CodePath = full
		a.Via = []callVia{{Name: addr.env, Kind: "env", Part: "base"}}
		if ub, ok := parseUnboundAddress(in.stated, false); ok {
			// written as placeholders: one item per piece (a host and a port)
			via := g.unboundVia(in.file, in.line, ub)
			if len(via) > 0 && via[0].Part != "port" {
				if via[0].Name != addr.env || via[0].Kind != "env" {
					if via[0].Kind == "symbol" || via[0].Name != addr.env {
						via[0].Symbol = via[0].Name
					}
					via[0].Name, via[0].Kind = addr.env, "env"
				}
				a.Via, a.Port = via, ub.port
			}
		}
		return a
	}
	a.CodePath = full
	if hostIsName(in.target) {
		// The text in host position is a name (a member, a variable, a key
		// spelled with capitals or underscores), never a host the code writes:
		// the record keeps the name as a via item and no host, port or base path.
		a.Via = []callVia{{Name: g.symbolExprAt(in.file, in.line, callAddressOf(in.target).host), Kind: "symbol", Part: "base"}}
		return a
	}
	if in.tgt.cfg != nil {
		// The base address is read through a name a file of the repository binds
		// (a configuration key, an environment variable, a default in code): the
		// record keeps the name, never a copy of the value. The host, the port and
		// the path of the value are the binding's; so is the word the loopback
		// renaming makes of the key (it is the via item's callee).
		a.Via = g.entryVia(in)
		return a
	}
	// the code writes the address: a literal at the call or a constant of the code
	a.Host, a.Port = authorityOf(in.target)
	base := ""
	a.BasePath = &base
	a.Via = g.entryVia(in)
	return a
}

// hostIsName says the host text of an address that has no scheme is a NAME, not
// a host the code writes: a host name is lower-case DNS labels (or an IP
// address), so a word with a capital letter or an underscore in host position
// is a member, a variable or a key. It is the one rule by which the text of a
// name may become a host: a name never does.
func hostIsName(target string) bool {
	a := callAddressOf(target)
	if a.scheme != "" || a.env != "" || a.template || a.bad != "" || a.host == "" {
		return false
	}
	if net.ParseIP(a.host) != nil || strings.ContainsAny(a.host, "${}()[]<>|,;") {
		return false
	}
	return !peerLowerDNS(a.host)
}

// symbolExprAt is the name as the code writes it where a call at line names an
// address by its last member: `settings.waterQualityUrl` for the stated
// `waterQualityUrl`, found in an interpolated string of the function around the
// line. The stated name itself when the code shows no single spelling.
func (g *Graph) symbolExprAt(file string, line int, name string) string {
	name = strings.TrimSpace(name)
	f := g.codeFile(file)
	if f == nil || name == "" {
		return name
	}
	lo, hi := 1, 1<<30
	best := -1
	for i, sc := range f.Scopes {
		if sc.Kind == lexis.ScopeFunc && sc.Line <= line && line <= sc.EndLine && (best < 0 || sc.Line >= f.Scopes[best].Line) {
			best = i
		}
	}
	if best >= 0 {
		lo, hi = f.Scopes[best].Line, f.Scopes[best].EndLine
	}
	found := map[string]bool{}
	for _, sl := range f.Strs {
		if sl.Line < lo || sl.Line > hi || f.CommentLine(sl.Line) {
			continue
		}
		for _, p := range sl.Parts {
			if e := strings.TrimSpace(p.Expr); p.IsExpr && placeholderExprRe.MatchString(e) && lastMemberOf(e) == name {
				found[e] = true
			}
		}
	}
	if len(found) != 1 {
		return name
	}
	for e := range found {
		return e
	}
	return name
}

// entryVia is the via item of a base address a config entry of the repository
// binds.
func (g *Graph) entryVia(in callAddrIn) []callVia {
	e := in.tgt.cfg
	if e == nil {
		if n := strings.TrimSpace(in.tgt.codeText); n != "" && !strings.HasPrefix(n, "/") && peerBareEnvRe.MatchString(n) {
			return []callVia{{Name: n, Kind: "env", Part: "base"}}
		}
		return nil
	}
	kind := "config"
	if peerBareEnvRe.MatchString(e.Key) {
		kind = "env"
	}
	// The value of the key is not written here: the repository's own configuration is a binding
	// (applyOwnBindings), found by this name.
	v := callVia{Name: e.Key, Kind: kind, Part: "base"}
	if t := strings.TrimSpace(in.tgt.codeText); t != "" && t != e.Key && !strings.HasPrefix(t, "/") {
		v.Symbol = t
	}
	return []callVia{v}
}

// configEntryLine is the line of the config file that states the entry: the
// line holding the key's last word and the value, else the value, else the key.
func (g *Graph) configEntryLine(e *ConfigEntry) int {
	src, ok := g.readSourceForConfig(e.File)
	if !ok {
		return 0
	}
	key := e.Key
	for _, sep := range []string{":", ".", "__"} {
		if i := strings.LastIndex(key, sep); i >= 0 {
			key = key[i+len(sep):]
		}
	}
	val := strings.TrimPrefix(strings.TrimPrefix(e.URL, "https://"), "http://")
	byValue, byKey := 0, 0
	for i, ln := range strings.Split(src, "\n") {
		hasKey := key != "" && strings.Contains(ln, key)
		hasVal := val != "" && strings.Contains(ln, val)
		switch {
		case hasKey && hasVal:
			return i + 1
		case hasVal && byValue == 0:
			byValue = i + 1
		case hasKey && byKey == 0:
			byKey = i + 1
		}
	}
	if byValue > 0 {
		return byValue
	}
	return byKey
}

// authorityOf reads host and port off an address: lower case, no scheme, user
// info, trailing dot or brackets.
func authorityOf(target string) (host, port string) {
	s := cleanCallTarget(stripCallMethod(target))
	if m := peerURLSchemeRe.FindStringSubmatch(s); m != nil {
		s = s[len(m[0]):]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if strings.HasPrefix(s, "[") {
		if end := strings.Index(s, "]"); end > 0 {
			host = s[1:end]
			if rest := s[end+1:]; strings.HasPrefix(rest, ":") && peerPortRe.MatchString(rest[1:]) {
				port = rest[1:]
			}
			return strings.ToLower(host), port
		}
	}
	host = s
	if i := strings.LastIndex(s, ":"); i >= 0 && peerPortRe.MatchString(s[i+1:]) {
		host, port = s[:i], s[i+1:]
	}
	return strings.ToLower(strings.TrimSuffix(host, ".")), port
}

// queryFragmentStart is where the query or the fragment of an address begins: the
// first `?` or `#` that is not part of a placeholder. A `#` followed by `{` is the
// interpolation of a path parameter (`/assets/#{id}`), and a `?` or `#` inside the
// braces of a placeholder (`${a?.b}`, `{a?}`) is part of its expression. -1 when
// the text has neither.
func queryFragmentStart(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case '?', '#':
			if depth > 0 || s[i] == '#' && i+1 < len(s) && s[i+1] == '{' {
				continue
			}
			return i
		}
	}
	return -1
}

// cutQueryFragment is s without its query and fragment (queryFragmentStart).
func cutQueryFragment(s string) string {
	if i := queryFragmentStart(s); i >= 0 {
		return s[:i]
	}
	return s
}

var recordParamRe = regexp.MustCompile(`^(?:\$|#)?\{[^{}]*(?:\{[^{}]*\})?[^{}]*\}$|^\[[^\[\]/]+\]$|^\$[A-Za-z_][A-Za-z0-9_]*$|^%[sdvq]$|^<[^<>/]*>$`)

// recordPath writes a path the way the contract does: it starts with "/",
// carries no query or fragment, a parameter segment (whatever the source's
// syntax) is "{}" and a segment nobody could determine is "**". Literal
// segments keep their case. "" is a path the call site does not write.
func recordPath(p string) string {
	p = cutQueryFragment(strings.TrimSpace(p))
	if p == "" {
		return ""
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch {
		case seg == "":
			continue
		case seg == "**":
			out = append(out, "**")
		case seg == "{?}" || strings.Contains(seg, "{?}"):
			out = append(out, "**")
		case strings.HasPrefix(validate.CanonicalRoutePath(seg), ":") || recordParamRe.MatchString(seg):
			out = append(out, "{}")
		case strings.ContainsAny(seg, "{}") || strings.Contains(seg, "${") || strings.Contains(seg, "%s"):
			out = append(out, "**") // a segment partly literal, partly computed
		default:
			out = append(out, seg)
		}
	}
	return "/" + strings.Join(out, "/")
}

// An instance value is a segment that IS a value: only digits, a UUID, a long
// hexadecimal or base64-like token, or an identifier with a number glued on
// after a separator (abc-123, item_7: a slug of one record). A segment that
// reads as an identifier (starts with a letter and is no such token: v1,
// v2beta1, oauth2, ipv4) is literal, a version or a name, never a value.
var (
	uuidSegRe   = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	digitsSegRe = regexp.MustCompile(`^\d+$`)
	hexSegRe    = regexp.MustCompile(`(?i)^[0-9a-f]{12,}$`)
	wordNumRe   = regexp.MustCompile(`^[A-Za-z]+[-_]\d+$`)
	tokenSegRe  = regexp.MustCompile(`^[A-Za-z0-9_\-+=]{16,}$`)
)

func isInstanceSegment(seg string) bool {
	if seg == "" || strings.HasPrefix(seg, ":") || strings.ContainsAny(seg, "{}<>[]") {
		return false // empty, or a parameter: the route's own
	}
	if digitsSegRe.MatchString(seg) || uuidSegRe.MatchString(seg) || hexSegRe.MatchString(seg) || wordNumRe.MatchString(seg) {
		return true
	}
	// base64-like: long, and mixing digits with upper and lower case letters
	// (a long word of letters alone is a name: getAllInvoicesForTheCustomer)
	if tokenSegRe.MatchString(seg) {
		var up, low, dig bool
		for _, r := range seg {
			switch {
			case r >= 'A' && r <= 'Z':
				up = true
			case r >= 'a' && r <= 'z':
				low = true
			case r >= '0' && r <= '9':
				dig = true
			}
		}
		return up && low && dig
	}
	return false
}

// unboundCall is a call whose base address is a name nothing in the repository
// gives a value, written with a path that has a literal segment.
type unboundCall struct {
	pieces []unboundPiece
	port   string // a literal port, when the address writes one
	path   string // the path as the call writes it, parameters as {name}
	// keyWord: the base is the word a caller passed for a table the wrapper indexes,
	// and the table's value for it reads as no base (the via item's kind is key)
	keyWord string
	// cfgKey: the base is a configuration key nothing in the repository binds, read by
	// a keyed read at the call (the via item's kind is config)
	cfgKey string
	// sink: what the request sink read where its address begins (an environment variable or a
	// configuration key), when the address the model stated names it as a placeholder; a base
	// the placeholder's own trace does not settle takes its name and kind from here
	sink *Part
}

// sinkBasePart is the environment variable or configuration key the request sink's address
// begins with, when a path follows it: what the sink read, as the code says it, whatever
// the model's spelling of the placeholder.
func sinkBasePart(fact Fact) *Part {
	if fact.site == nil {
		return nil
	}
	ps := fact.site.URL.Parts
	if len(ps) < 2 || (ps[0].Kind != PartKey && ps[0].Kind != PartEnv) || ps[0].Text == "" ||
		ps[1].Kind != PartLit || !strings.HasPrefix(ps[1].Text, "/") {
		return nil
	}
	p := ps[0]
	return &p
}

// unboundPiece is one variable of the base address.
type unboundPiece struct {
	part string // base | host | port
	expr string // the expression inside the placeholder
}

var placeholderExprRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(?:\??\.[A-Za-z_][A-Za-z0-9_$]*|\[["'][A-Za-z0-9_.\-]+["']\])*$`)

// parseUnboundAddress reads a stated call target as placeholders in front of a
// path: `${base}/x/y`, `http://${host}:${port}/x`, `${host}:8080/x`. Nothing
// else is an unbound base: a literal glued to a placeholder is a template, a
// call expression is code, a bare name is no variable. needPath says the path
// must have a literal segment.
func parseUnboundAddress(raw string, needPath bool) (*unboundCall, bool) {
	s := strings.TrimSpace(stripCallMethod(raw))
	s = strings.Trim(s, "`'\"")
	scheme := ""
	if m := peerURLSchemeRe.FindStringSubmatch(s); m != nil {
		if !peerCallSchemes[strings.ToLower(m[1])] {
			return nil, false
		}
		scheme, s = m[0], s[len(m[0]):]
	}
	// the address ends at the first slash outside a placeholder
	end, depth := -1, 0
	for i := 0; i < len(s) && end < 0; i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case '/':
			if depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		return nil, false
	}
	addr, path := s[:end], s[end:]
	type tok struct {
		ph   bool
		text string
	}
	var toks []tok
	for i := 0; i < len(addr); {
		start := i
		switch {
		case strings.HasPrefix(addr[i:], "${") || strings.HasPrefix(addr[i:], "#{") || addr[i] == '{':
			open := strings.IndexByte(addr[i:], '{') + i
			d, j := 0, open
			for ; j < len(addr); j++ {
				if addr[j] == '{' {
					d++
				} else if addr[j] == '}' {
					d--
					if d == 0 {
						break
					}
				}
			}
			if j >= len(addr) {
				return nil, false
			}
			toks = append(toks, tok{ph: true, text: strings.TrimSpace(addr[open+1 : j])})
			i = j + 1
		default:
			for i < len(addr) && !strings.HasPrefix(addr[i:], "${") && !strings.HasPrefix(addr[i:], "#{") && addr[i] != '{' {
				i++
			}
			toks = append(toks, tok{text: addr[start:i]})
		}
	}
	u := &unboundCall{}
	ok := func(t tok) bool { return t.ph && t.text != "?" && placeholderExprRe.MatchString(t.text) }
	switch {
	case len(toks) == 1 && ok(toks[0]):
		part := "base"
		if scheme != "" {
			part = "host"
		}
		u.pieces = []unboundPiece{{part, toks[0].text}}
	case len(toks) == 3 && ok(toks[0]) && !toks[1].ph && toks[1].text == ":" && ok(toks[2]):
		u.pieces = []unboundPiece{{"host", toks[0].text}, {"port", toks[2].text}}
	case len(toks) == 3 && ok(toks[0]) && !toks[1].ph && toks[1].text == ":" && !toks[2].ph && peerPortRe.MatchString(toks[2].text):
		u.pieces = []unboundPiece{{"host", toks[0].text}}
		u.port = toks[2].text
	case len(toks) == 2 && ok(toks[0]) && !toks[1].ph && strings.HasPrefix(toks[1].text, ":") && peerPortRe.MatchString(toks[1].text[1:]):
		u.pieces = []unboundPiece{{"host", toks[0].text}}
		u.port = toks[1].text[1:]
	default:
		return nil, false
	}
	// the path: query and fragment go, a parameter is {name}
	path = cutQueryFragment(path)
	literal := false
	var segs []string
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		if seg == "" {
			continue
		}
		if name, isParam := paramSegmentName(seg); isParam {
			segs = append(segs, "{"+name+"}")
			continue
		}
		if !strings.ContainsAny(seg, "{}$%<>") {
			literal = true
		}
		segs = append(segs, seg)
	}
	if needPath && !literal {
		return nil, false
	}
	u.path = "/" + strings.Join(segs, "/")
	return u, true
}

var callParamWordRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// paramSegmentName: the segment is one parameter written ${a.b}, {a}, #{a},
// $a, <a> or :a; name is its last word ("" for %s and {}).
func paramSegmentName(seg string) (string, bool) {
	if !(recordParamRe.MatchString(seg) || strings.HasPrefix(validate.CanonicalRoutePath(seg), ":") || strings.HasPrefix(seg, ":")) {
		return "", false
	}
	words := callParamWordRe.FindAllString(seg, -1)
	if len(words) == 0 || strings.HasPrefix(seg, "%") {
		return "", true
	}
	return words[len(words)-1], true
}

// unboundCallOf reads the address a dropped call stated, and what the request
// sink says, as an unbound base.
func (g *Graph) unboundCallOf(fact Fact) (*unboundCall, bool) {
	key := ""
	if fact.site != nil {
		key = fact.site.keyWord
	}
	if u, ok := parseUnboundAddress(fact.Target, true); ok {
		u.keyWord = key
		u.sink = sinkBasePart(fact)
		return u, true
	}
	if fact.site != nil {
		if st := fact.site.Target(); st != "" && st != strings.TrimSpace(fact.Target) {
			u, ok := parseUnboundAddress(st, true)
			if ok {
				u.keyWord = key
			}
			return u, ok
		}
	}
	// a key the call reads where its address begins: the address is written with the
	// key's name in front of the path, which is no placeholder but stands as one
	if fact.site != nil && len(fact.site.URL.Parts) > 0 && fact.site.URL.Parts[0].Kind == PartKey {
		k := fact.site.URL.Parts[0].Text
		for _, t := range []string{strings.TrimSpace(fact.Target), fact.site.Target()} {
			if placeholderExprRe.MatchString(k) && strings.HasPrefix(t, k+"/") {
				if u, ok := parseUnboundAddress("{"+k+"}"+t[len(k):], true); ok {
					u.cfgKey = k
					return u, true
				}
			}
		}
	}
	return nil, false
}

// unboundVia traces each variable of the base address, with the value
// resolver, to the environment variable or configuration key it is read from;
// where the trace ends at a symbol the symbol is the name.
func (g *Graph) unboundVia(file string, line int, u *unboundCall) []callVia {
	out := make([]callVia, 0, len(u.pieces))
	for _, p := range u.pieces {
		if p.expr == "" || p.expr == "_" {
			// "_" is how the call summary spells a part nothing names: unknown
			// is an absent item, never a symbol called "_".
			continue
		}
		v := callVia{Name: p.expr, Kind: "symbol", Part: p.part}
		if u.cfgKey != "" && p.expr == u.cfgKey {
			v.Kind = "config"
			out = append(out, v)
			continue
		}
		if u.keyWord != "" && p.expr == u.keyWord {
			// a word a caller passes for a table the wrapper indexes: nothing the code
			// writes at the caller or at the table reads as the base, the word names it
			v.Kind = "key"
			out = append(out, v)
			continue
		}
		val := g.resolver().Resolve(file, p.expr, line)
		if len(val.Parts) == 1 {
			switch part := val.Parts[0]; part.Kind {
			case PartEnv:
				v.Name, v.Kind = part.Text, "env"
				g.noteDefaultBinding(file, line, val, part.Text, part.Default)
			case PartKey:
				v.Name, v.Kind = part.Text, "config"
				g.noteDefaultBinding(file, line, val, part.Text, part.Default)
			}
		}
		if v.Kind == "symbol" && (p.part == "base" || p.part == "host") {
			// a name a keyed read fills where the address begins: the key it reads
			if kv, ok := g.keyReadBase(file, line, p.expr); ok {
				v.Name, v.Kind = kv.Parts[0].Text, "config"
			}
		}
		if v.Kind == "symbol" && u.sink != nil && p.part == "base" && len(out) == 0 {
			// the sink read an environment variable or a key where its address begins: its name and
			// kind, whatever the model's spelling of the placeholder (never a symbol)
			v.Name, v.Kind = u.sink.Text, "config"
			if u.sink.Kind == PartEnv {
				v.Kind = "env"
			}
			g.noteDefaultBinding(file, line, Value{}, u.sink.Text, u.sink.Default)
			out = append(out, v)
			continue
		}
		if v.Kind == "symbol" {
			// a name the type was given when it was built: the name is what the construction site writes
			if name, kind, ok := g.ctorSiteName(file, line, p.expr); ok {
				v.Name, v.Kind = name, kind
			}
		}
		if p.expr != v.Name {
			v.Symbol = p.expr
		}
		out = append(out, v)
	}
	return out
}

// keepUnboundCall keeps a call whose base address nothing binds as a reference
// (W13): the caller's statement "I request METHOD path", queued with the
// record of the call (the name in via) and settled by linkPendingCalls as an
// outbound call that never becomes an endpoint this repository serves. No
// external_system, no CALLS_SERVICE and no node named after the variable.
func (g *Graph) keepUnboundCall(counts createdCounts, domainKey string, revisionID int64, filePath string, fact Fact, ub *unboundCall, fromNodeKey string, fromID int64, extractorID string) (createdCounts, *UnresolvedRef, error) {
	sub, ctx, line := ub.path, "fetch", fact.Line
	if fact.Origin != configUseOrigin {
		sub, ctx, line = g.siteAnchor(filePath, fact, fact.Method, ub.path, ub.path, ctx)
	}
	rec := g.buildCallAddr(callAddrIn{file: filePath, line: line, method: fact.Method, stated: fact.Target, unbound: ub})
	am := map[string]any{"substring": sub, "url": fact.Target, "method": fact.Method, "addr": rec.record()}
	if line > 0 && fact.Origin != configUseOrigin {
		am["line"] = line
	}
	if ctx != "" {
		am["context"] = ctx
	}
	assertion, _ := json.Marshal(am)
	g.queueCall(pendingCall{
		kind: "http_call", fromNodeKey: fromNodeKey, fromID: fromID,
		file: filePath, line: line, method: fact.Method, path: ub.path,
		assertion: string(assertion), extractorID: extractorID, reference: true,
		addressee: rec.addressee(),
	})
	// A name that says it holds an address ends in the same nodes and edges
	// whether it is an environment variable or a symbol: the arrow to the system
	// its words name, beside the reference (an env name of this kind takes the
	// ordinary path and has both). A field of a record the client is given is data:
	// its words say a role (partner.hookUrl), and no system is named after a role.
	if callee := arrowCallee(rec); callee != "" && (fact.site == nil || !fact.site.recordBase) {
		counts = g.callServiceArrow(counts, domainKey, revisionID, filePath, line, callee, fromNodeKey, fromID, string(assertion), extractorID)
	}
	return g.skip(counts, "")
}

// nameSaysAddress says the last member of a symbol ends in a word that says it
// holds an address (clinicsServiceUrl, SETTINGS_HOST): the same test an
// environment variable's name passes (peerAddressNamed), for the spellings a
// symbol has.
func nameSaysAddress(sym string) bool {
	last := lastMemberOf(sym)
	var toks []string
	for _, part := range strings.FieldsFunc(last, func(r rune) bool { return r == '_' || r == '-' || r == ' ' }) {
		for _, w := range camelSplitRe.FindAllString(part, -1) {
			toks = append(toks, splitAddressRun(w)...)
		}
	}
	if len(toks) < 2 {
		return false
	}
	switch toks[len(toks)-1] {
	case "url", "uri", "host", "addr", "endpoint":
		return true
	}
	return false
}

// arrowCallee is the system a kept call whose base address is a symbol (or a
// configuration key nothing binds, W13b 1e) that says it holds an address is an arrow to: the symbol's words without the
// words that only say "address". "" for any other call.
func arrowCallee(a callAddr) string {
	if a.Host != "" || len(a.Via) == 0 {
		return ""
	}
	v := a.Via[0]
	if (v.Kind != "symbol" && v.Kind != "config") || (v.Part != "base" && v.Part != "host") || !nameSaysAddress(v.Name) {
		return ""
	}
	return v.callee()
}

// callServiceArrow writes the CALLS_SERVICE arrow of a call to the system the
// name's words stand for, the way the ordinary path of an http_call does: a
// service of the domain that carries the name, else the external system of that
// name. The deterministic pass writes it as an inference and leaves an ambiguous
// name without an arrow.
func (g *Graph) callServiceArrow(counts createdCounts, domainKey string, revisionID int64, filePath string, line int, callee, fromNodeKey string, fromID int64, assertion, extractorID string) createdCounts {
	var toKey string
	var toID int64
	if aliases, err := g.store.ListAliasesByNormalized(strings.ToLower(callee), "dns"); err == nil && len(aliases) > 0 {
		if g.detOn() && len(aliases) > 1 {
			return counts
		}
		if node, err := g.store.GetNodeByID(aliases[0].NodeID); err == nil {
			toKey, toID = node.NodeKey, node.NodeID
		}
	}
	if toKey == "" {
		if svc := g.ownServiceByName(domainKey, callee); svc != nil {
			toKey, toID = svc.NodeKey, svc.NodeID
		}
	}
	if toKey == "" {
		toKey = canonicalNodeKey("service:external_system:" + domainKey + ":" + callee)
		toID = g.ensureNodeID(domainKey, revisionID, toKey, callee, "")
	}
	derivation, confidence := "linked", 0.85
	if g.detOn() {
		derivation, confidence = "inferred", detNameMatchConfidence
	}
	edgeKey := fromNodeKey + "->" + toKey + ":CALLS_SERVICE"
	if _, err := g.store.UpsertEdge(store.EdgeRow{
		EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toKey, FromNodeID: fromID, ToNodeID: toID,
		EdgeType: "CALLS_SERVICE", DerivationKind: derivation, Active: true,
		LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
		Metadata: "{}", ValidFromRevisionID: 0,
	}); err != nil {
		return counts
	}
	counts.edges++
	if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
		TargetKind: "edge", SourceKind: "file", FilePath: filePath, LineStart: line, LineEnd: line,
		ExtractorID: extractorID, ExtractorVersion: "1.0", Confidence: confidence, RevisionID: revisionID,
		AssertionKind: "text_contains", Assertion: assertion,
	}); err == nil {
		counts.evidence++
	}
	return counts
}

// ctorSiteName reads a name that is a constructor parameter of the type the
// call is in at the place the type is constructed: the argument every site
// passes, as a name (an environment variable or a key when the resolver
// traces it to one, else the expression the site writes).
func (g *Graph) ctorSiteName(file string, line int, expr string) (name, kind string, ok bool) {
	expr = strings.TrimSpace(expr)
	if !ctorIdentRe.MatchString(expr) {
		return "", "", false
	}
	cp, isParam := ctorParamOf(g.codeFile(file), expr, line)
	if !isParam {
		return "", "", false
	}
	arg, _, one := g.theCtorArg(file, cp)
	if !one || !placeholderExprRe.MatchString(arg.Text) {
		return "", "", false
	}
	g.noteCtor(file, cp, arg)
	if val := g.resolver().Resolve(arg.File, arg.Text, arg.Line); len(val.Parts) == 1 {
		switch part := val.Parts[0]; part.Kind {
		case PartEnv:
			return part.Text, "env", true
		case PartKey:
			return part.Text, "config", true
		}
	}
	return arg.Text, "symbol", true
}
