package graph

import (
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/addrname"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// The repository's own values are bindings (address contract, Amendment 2). A value a configuration
// file of the repository gives a name, and a default the code writes where it reads a name, are
// written as BINDS_ADDRESS rows of origin "config" and "default", apart from the calls: a call
// keeps the name (via[].name), and the value lives here, once, so that a change of it moves every
// call that reads the name. Their source node is the service that owns the file; their targets
// follow the same rules as a deployment's; they pass the same address test.

// noteDefaultBinding remembers the default the code writes where it reads name: the value is the
// resolver's PartEnv or PartKey default, the line is where the code writes it.
func (g *Graph) noteDefaultBinding(file string, line int, val Value, name, def string) {
	name, def = strings.TrimSpace(name), strings.TrimSpace(def)
	if g.ownDefaults == nil || name == "" || def == "" || file == "" {
		return
	}
	site := g.defaultSite(file, line, val, def)
	if site.Line <= 0 {
		return
	}
	k := name + "\x00" + site.File + "\x00" + itoa(site.Line)
	if _, ok := g.ownDefaults[k]; ok {
		return
	}
	g.ownDefaults[k] = EnvBinding{Var: name, Value: def, Site: site, Env: "base", Origin: BindOriginDefault}
}

// defaultSite is the line that writes a default: the definition the resolver followed that holds
// the text, else the line of the read itself when it holds it.
func (g *Graph) defaultSite(file string, line int, val Value, def string) PrefixSite {
	for _, s := range val.Sites {
		if s.File != "" && s.Line > 0 && strings.Contains(s.Text, def) {
			return s
		}
	}
	if src, ok := g.readSourceForConfig(file); ok {
		lines := strings.Split(src, "\n")
		if line >= 1 && line <= len(lines) && strings.Contains(lines[line-1], def) {
			return PrefixSite{File: file, Line: line, Text: strings.TrimSpace(strings.TrimSuffix(lines[line-1], "\r"))}
		}
		for i, l := range lines {
			if strings.Contains(l, def) && i+1 >= line-3 && i+1 <= line+3 {
				return PrefixSite{File: file, Line: i + 1, Text: strings.TrimSpace(strings.TrimSuffix(l, "\r"))}
			}
		}
	}
	return PrefixSite{}
}

// configBindings are the values of the repository's own files the config table holds as address entries,
// as bindings (W13b Amendment 4): a document the code reads gives rows of origin "config" under the name
// as the document spells it and the environment its own name states; a value the code writes in a source
// file is a row of origin "default" under the name it is read by, in environment "base". An entry that is
// another name for a read's value (ConfigEntry.AliasOf) is returned apart, to be listed in the `as` of
// that row. An entry of a document nobody reads gives no row and a ledger row of its own.
//
// A document's value is an address with a scheme (ConfigHosts.Entries) or a bare host, with or without a
// port, under a name that says it holds an address (ConfigHosts.HostValues): both are rows. So are the
// entries of the environment files beside the code (ConfigHosts.EnvDocs).
func (g *Graph) configBindings(services []store.NodeRow, seenDeploy map[string]bool) (rows, aliases []EnvBinding) {
	c := g.domainConfig
	if c == nil {
		return nil, nil
	}
	lx := lexicon.Default()
	envReads := map[string][]EnvRead{}
	for _, r := range c.EnvReads {
		envReads[r.Name] = append(envReads[r.Name], r)
	}
	type ownerAnswer struct {
		svc     *store.NodeRow
		several bool
	}
	owners := map[string]ownerAnswer{}
	ownerOf := func(file string) (*store.NodeRow, bool) {
		if a, ok := owners[file]; ok {
			return a.svc, a.several
		}
		svc, several := ownerServiceOfFile(services, file)
		owners[file] = ownerAnswer{svc, several}
		return svc, several
	}
	entry := func(e *ConfigEntry, hostOnly bool) {
		if e.File == "" || e.Key == "" || (!hostOnly && e.URL == "") || (hostOnly && e.Host == "") {
			return
		}
		doc := lx.ConfigDocument(e.File)
		if hostOnly && !doc {
			return // a bare host the code writes is a default the resolver tells, not a table row
		}
		var line int
		var text, value string
		if hostOnly {
			line, text, value = g.hostValueAt(e)
		} else if line = g.configEntryLine(e); line > 0 {
			text, value = g.configValueAt(e, line)
		}
		if line <= 0 {
			return
		}
		b := EnvBinding{Var: e.Key, Value: value, Site: PrefixSite{File: e.File, Line: line, Text: text}}
		if !doc {
			// A value the code writes: a default under the name it is read by (or its own name).
			b.Env, b.Origin = "base", BindOriginDefault
			if e.AliasOf != "" {
				b.As = []string{e.AliasOf} // the name of the read this one is another name of, until it is attached
				aliases = append(aliases, b)
				return
			}
			rows = append(rows, b)
			return
		}
		// A document: a binding only when the repository's code reads it.
		raw, _ := json.Marshal(b)
		note := func(outcome, code, detail string) {
			g.note(Disposition{File: e.File, Line: line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: outcome, Code: code, Detail: detail})
		}
		if seenDeploy[e.File+"\x00"+e.Key] {
			note(OutcomeMerged, CodeBindOwnSeen, "a deployment document of this file gives the name the same value")
			return
		}
		if addrname.ExampleFile(e.File) {
			note(OutcomeDropped, CodeBindExample, "the file name says it is an example or a template: it is not read as configuration")
			return
		}
		var envNote string
		b.Env, envNote = addrname.EnvOfOwnFile(e.File)
		b.Origin = BindOriginConfig
		add := func(r EntryReader, reader *store.NodeRow) {
			row := b
			row.Reader = r.How + " at " + r.File + ":" + itoa(r.Line)
			if reader != nil {
				row.readerID = reader.NodeID
			}
			rows = append(rows, row)
		}
		switch {
		case e.Reader != nil:
			// a document no service owns is the document of the service whose code names it or spells its key
			var reader *store.NodeRow
			if owner, several := ownerOf(e.File); owner == nil && !several {
				reader, _ = ownerOf(e.Reader.File)
			}
			add(*e.Reader, reader)
		case lx.EnvFile(path.Base(e.File)):
			readers := envFileReaders(e.File, envReads[e.Key], ownerOf, len(services) == 0)
			if len(readers) == 0 {
				note(OutcomeDropped, CodeBindNotRead, notReadDetail)
				return
			}
			for _, r := range readers {
				add(EntryReader{How: ReaderEnv, File: r.read.File, Line: r.read.Line}, r.svc)
			}
		default:
			note(OutcomeDropped, CodeBindNotRead, notReadDetail)
			return
		}
		if envNote != "" {
			note(OutcomeKept, CodeBindEnvAmbiguous, envNote)
		}
	}
	for i := range c.Entries {
		entry(&c.Entries[i], false)
	}
	for i := range c.HostValues {
		entry(&c.HostValues[i], true)
	}
	for i := range c.EnvDocs {
		entry(&c.EnvDocs[i], c.EnvDocs[i].URL == "")
	}
	return rows, aliases
}

const notReadDetail = "no code of the repository reads the document: no literal names it, none spells the key, and no source file of a service the file belongs to reads the variable"

// envReader is a service that reads a variable of an environment file, with its first read.
type envReader struct {
	svc  *store.NodeRow // nil = the service that owns the file
	read EnvRead
}

// envFileReaders are the services that read a variable of an environment file. The file belongs to the
// service that owns it (the deepest service root above it); when that service reads the variable, it is
// the reader. A file whose owner does not read the variable, or that lies above every service (the root
// of a workspace: config/prod.env beside apps/), belongs to the services below the owner's root, the whole
// repository when nobody owns it: each of them that reads the variable is a reader, and where several
// read it, those whose root shares the longest directory path with the file. A service whose root is not
// below the owner's reads another environment, not this file. Sorted by root. A repository that declares no
// service at all (noService) is one unit: any read of the variable in it reads the file.
func envFileReaders(file string, reads []EnvRead, ownerOf func(string) (*store.NodeRow, bool), noService bool) []envReader {
	if len(reads) == 0 {
		return nil
	}
	if noService {
		return []envReader{{read: reads[0]}}
	}
	owner, several := ownerOf(file)
	if several {
		return nil
	}
	scope := ""
	if owner != nil {
		scope = serviceRoot(owner)
	}
	first := map[int64]envReader{}
	var order []int64
	for _, r := range reads {
		svc, _ := ownerOf(r.File)
		if svc == nil {
			continue
		}
		if owner != nil && svc.NodeID == owner.NodeID {
			return []envReader{{read: r}}
		}
		if !strings.HasPrefix(serviceRoot(svc), scope) {
			continue
		}
		if _, ok := first[svc.NodeID]; !ok {
			first[svc.NodeID] = envReader{svc: svc, read: r}
			order = append(order, svc.NodeID)
		}
	}
	dir := ""
	if d := path.Dir(file); d != "." {
		dir = d + "/"
	}
	best := -1
	var out []envReader
	for _, id := range order {
		r := first[id]
		n := sharedDirLen(dir, serviceRoot(r.svc))
		switch {
		case n > best:
			best, out = n, []envReader{r}
		case n == best:
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return serviceRoot(out[i].svc) < serviceRoot(out[j].svc) })
	return out
}

// serviceRoot is the directory a service lives in, with a trailing slash; "" is the repository's root.
func serviceRoot(n *store.NodeRow) string {
	dir := path.Dir(strings.ReplaceAll(n.FilePath, "\\", "/"))
	if n.FilePath == "" || dir == "." {
		return ""
	}
	return dir + "/"
}

// sharedDirLen is the length of the directory path two directories (each "" or ending in a slash) share.
func sharedDirLen(a, b string) int {
	n := 0
	for i := 0; i < len(a) && i < len(b) && a[i] == b[i]; i++ {
		if a[i] == '/' {
			n = i + 1
		}
	}
	return n
}

// hostValueAt is where a document gives a name a bare host, and the value as the line writes it: the host
// with the port that follows it. The line is the first that holds the name and the host.
func (g *Graph) hostValueAt(e *ConfigEntry) (line int, text, value string) {
	src, ok := g.readSourceForConfig(e.File)
	if !ok {
		return 0, "", ""
	}
	key := e.Key
	for _, sep := range []string{":", ".", "__"} {
		if i := strings.LastIndex(key, sep); i >= 0 {
			key = key[i+len(sep):]
		}
	}
	for i, l := range strings.Split(src, "\n") {
		l = strings.TrimSuffix(l, "\r")
		k := strings.Index(l, key)
		if k < 0 {
			continue
		}
		h := strings.Index(strings.ToLower(l[k+len(key):]), e.Host)
		if h < 0 {
			continue
		}
		start := k + len(key) + h
		end := start + len(e.Host)
		for end < len(l) && (l[end] == ':' || l[end] >= '0' && l[end] <= '9') {
			end++
		}
		text = strings.TrimSpace(l)
		if len(text) > 300 {
			text = strings.TrimSpace(text[:300])
		}
		return i + 1, text, strings.TrimSuffix(l[start:end], ":")
	}
	return 0, "", ""
}

// configValueAt is the value of an entry as the file writes it, with the line's text: the address
// from its scheme up to the quote, space or separator that ends it; the table's own copy (address
// and base path) when the line does not hold it.
func (g *Graph) configValueAt(e *ConfigEntry, line int) (text, value string) {
	value = e.URL + e.BasePath
	src, ok := g.readSourceForConfig(e.File)
	if !ok {
		return "", value
	}
	lines := strings.Split(src, "\n")
	if line < 1 || line > len(lines) {
		return "", value
	}
	l := strings.TrimSuffix(lines[line-1], "\r")
	text = strings.TrimSpace(l)
	if len(text) > 300 {
		text = strings.TrimSpace(text[:300])
	}
	if e.PathWithheld {
		// the table kept no path: the address as the line writes it
		host := strings.TrimPrefix(strings.TrimPrefix(e.URL, "https://"), "http://")
		if i := strings.Index(l, host); i >= 0 {
			start := i
			for start > 0 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+.-:/", rune(l[start-1])) {
				start--
			}
			end := i + len(host)
			for end < len(l) && !strings.ContainsRune(" \t\"'`,;)}]", rune(l[end])) {
				end++
			}
			if v := l[start:end]; strings.Contains(v, "://") {
				value = v
			}
		}
	}
	return text, value
}

// ownerServiceOfFile is the service that owns a file of the repository: the active service whose
// root directory is the deepest prefix of the file, a package manifest's service before another
// file's. A nil result with several = the file is owned by several alike.
func ownerServiceOfFile(nodes []store.NodeRow, file string) (svc *store.NodeRow, several bool) {
	bestLen, bestRank := -1, 1<<30
	var best []*store.NodeRow
	for i := range nodes {
		n := &nodes[i]
		if n.FilePath == "" {
			continue
		}
		dir := path.Dir(strings.ReplaceAll(n.FilePath, "\\", "/"))
		prefix := ""
		if dir != "." {
			prefix = dir + "/"
		}
		if !strings.HasPrefix(file, prefix) {
			continue
		}
		rank := 1
		if manifestkind.IsPackage(path.Base(n.FilePath)) {
			rank = 0
		}
		switch {
		case len(prefix) > bestLen || len(prefix) == bestLen && rank < bestRank:
			bestLen, bestRank, best = len(prefix), rank, []*store.NodeRow{n}
		case len(prefix) == bestLen && rank == bestRank:
			best = append(best, n)
		}
	}
	switch len(best) {
	case 0:
		return nil, false
	case 1:
		return best[0], false
	}
	return nil, true
}

// bindingRow is one binding with the node it comes from.
type bindingRow struct {
	b       EnvBinding
	fromKey string
	fromID  int64
}

// ownBindingRows are the config and default bindings of the repository with their source nodes;
// a value no service owns is a ledger row and no binding. In a repository that declares no service at
// all nothing can own a file: the repository is one unit, and a row of a document it reads comes from the
// node of the document, the way a row of an address table does.
func (g *Graph) ownBindingRows(domainKey string, revisionID int64, deploy []EnvBinding) []bindingRow {
	seenDeploy := map[string]bool{}
	for _, b := range deploy {
		seenDeploy[b.Site.File+"\x00"+b.Var] = true
	}
	services, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service", Status: "active"})
	table, aliases := g.configBindings(services, seenDeploy)
	// A default a call noted at a line the table holds too is one row (the call's).
	var own []EnvBinding
	have := map[string]bool{}
	keys := make([]string, 0, len(g.ownDefaults))
	for k := range g.ownDefaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b := g.ownDefaults[k]
		have[b.Var+"\x00"+b.Site.File+"\x00"+itoa(b.Site.Line)] = true
		own = append(own, b)
	}
	// A default the statements of a source file give (E1, E1b) where no call noted it.
	st := g.statementDefaults()
	for _, b := range st.rows {
		k := b.Var + "\x00" + b.Site.File + "\x00" + itoa(b.Site.Line)
		if have[k] {
			continue
		}
		have[k] = true
		own = append(own, b)
	}
	for _, m := range st.misses {
		g.note(Disposition{File: m.file, Line: m.line, Kind: "binding", Origin: OriginConfig, Stage: StageLink,
			Outcome: OutcomeDropped, Code: CodeBindDefaultAmbiguous, Detail: m.detail})
	}
	for _, b := range table {
		if b.Origin == BindOriginDefault && have[b.Var+"\x00"+b.Site.File+"\x00"+itoa(b.Site.Line)] {
			continue
		}
		own = append(own, b)
	}
	own = attachAsNames(g, own, aliases)
	var rows []bindingRow
	for _, b := range own {
		raw, _ := json.Marshal(b)
		target, ok := addrname.BindingTarget(b.Var, b.Value)
		if !ok {
			continue // no address of a service (a loopback host, a plain word): no binding, wherever it is written
		}
		b.Target = target
		svc, several := ownerServiceOfFile(services, b.Site.File)
		if b.readerID != 0 {
			// an environment file above the service that reads it: the row is the reader's
			svc, several = nil, false
			for i := range services {
				if services[i].NodeID == b.readerID {
					svc = &services[i]
				}
			}
		}
		switch {
		case several:
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: OutcomeDropped, Code: CodeBindOwnerSeveral, Detail: "several services own the file alike"})
			continue
		case svc == nil && len(services) == 0 && b.Origin == BindOriginConfig:
			// only a document's row: the table is read whole by every resolve, so a row written before the
			// services were known is closed by the resolve that knows them (retireOwnBindings); a default
			// is written where its call is read and would stay beside the service's row
			key := canonicalNodeKey(g.fileKey(domainKey, b.Site.File, "file"))
			id := g.ensureNodeID(domainKey, revisionID, key, path.Base(b.Site.File), b.Site.File)
			if id == 0 {
				g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
					Outcome: OutcomeDropped, Code: CodeBindNoOwner, Detail: "the repository declares no service and the node of the file could not be made"})
				continue
			}
			rows = append(rows, bindingRow{b: b, fromKey: key, fromID: id})
			continue
		case svc == nil:
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: OutcomeDropped, Code: CodeBindNoOwner, Detail: "no service owns the file"})
			continue
		}
		b.Unit = svc.Name
		rows = append(rows, bindingRow{b: b, fromKey: svc.NodeKey, fromID: svc.NodeID})
	}
	return rows
}

// attachAsNames lists each alias entry in the `as` of the row of the read it is another name of: the row of
// origin default of the same file under the name that is read, the nearest by line. An alias whose read has
// no row stays a row of its own (a value with no read the pass can tell).
func attachAsNames(g *Graph, own, aliases []EnvBinding) []EnvBinding {
	for _, a := range aliases {
		read := a.As[0]
		best := -1
		for i := range own {
			r := &own[i]
			if r.Origin != BindOriginDefault || r.Var != read || r.Site.File != a.Site.File {
				continue
			}
			if best < 0 || absInt(r.Site.Line-a.Site.Line) < absInt(own[best].Site.Line-a.Site.Line) {
				best = i
			}
		}
		raw, _ := json.Marshal(a)
		if best < 0 {
			a.As = nil
			own = append(own, a)
			continue
		}
		own[best].As = appendSortedUnique(own[best].As, a.Var)
		g.note(Disposition{File: a.Site.File, Line: a.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
			Outcome: OutcomeMerged, Code: CodeBindAsName, Detail: "another name of the value of the read " + read + ": listed in the as of its row"})
	}
	return foldAssignedNames(g, own)
}

// foldAssignedNames removes the row of a name that another row of the same line lists in its `as`: a call
// that reads the key the code assigns the read to notes a default under that key, and the table row of the
// read already lists the key.
func foldAssignedNames(g *Graph, own []EnvBinding) []EnvBinding {
	site := func(b EnvBinding) string { return b.Site.File + "\x00" + itoa(b.Site.Line) + "\x00" + b.Value }
	listed := map[string]map[string]bool{}
	for _, b := range own {
		if b.Origin != BindOriginDefault || len(b.As) == 0 {
			continue
		}
		k := site(b)
		if listed[k] == nil {
			listed[k] = map[string]bool{}
		}
		for _, n := range b.As {
			listed[k][n] = true
		}
	}
	out := own[:0:0]
	for _, b := range own {
		if b.Origin == BindOriginDefault && len(b.As) == 0 && listed[site(b)][b.Var] {
			raw, _ := json.Marshal(b)
			g.note(Disposition{File: b.Site.File, Line: b.Site.Line, Kind: "binding", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: OutcomeMerged, Code: CodeBindAsName, Detail: "a name another row of the line lists in its as: one row"})
			continue
		}
		out = append(out, b)
	}
	return out
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func appendSortedUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	list = append(list, s)
	sort.Strings(list)
	return list
}

// applyUnits writes the units the deployment documents declare: the node of each (the repository's
// own service when it has one of that name, else a service node of status external) and, at the
// line that declares it, an evidence row that carries the unit record (role "unit").
func (g *Graph) applyUnits(domainKey string, revisionID int64, result *ResolveExtractionsResult) error {
	c := g.domainConfig
	if c == nil || len(c.Units) == 0 {
		return nil
	}
	units := append([]DeployUnit(nil), c.Units...)
	sort.SliceStable(units, func(i, j int) bool {
		if units[i].Name != units[j].Name {
			return units[i].Name < units[j].Name
		}
		if units[i].Site.File != units[j].Site.File {
			return units[i].Site.File < units[j].Site.File
		}
		return units[i].Site.Line < units[j].Site.Line
	})
	for _, u := range units {
		raw, _ := json.Marshal(u)
		key, id := g.unitNode(domainKey, revisionID, u.Name)
		if id == 0 {
			g.note(Disposition{File: u.Site.File, Line: u.Site.Line, Kind: "unit", Origin: OriginConfig, Stage: StageLink, Raw: raw,
				Outcome: OutcomeDropped, Code: CodeUnitNoNode, Detail: "the node could not be made"})
			continue
		}
		assertion, _ := json.Marshal(map[string]any{"substring": u.Site.Text, "addr": u.record()})
		if _, err := g.resolverNodeEvidence(key, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: u.Site.File, LineStart: u.Site.Line, LineEnd: u.Site.Line,
			ExtractorID: "chronicle-deploy-units", ExtractorVersion: "1.0", Confidence: 0.9, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}); err != nil {
			return err
		}
		result.EvidenceCreated++
		g.note(Disposition{File: u.Site.File, Line: u.Site.Line, Kind: "unit", Origin: OriginConfig, Stage: StageLink, Raw: raw,
			Outcome: OutcomeAdded, Code: CodeUnitAdd, Result: key})
	}
	return nil
}

// noteNamedTables writes the ledger row of every config map the scan found to be the table of a declared unit by its
// name (W13b part 5, D2): its rows are written as that unit's bindings, and this row says why.
func (g *Graph) noteNamedTables() {
	c := g.domainConfig
	if c == nil || len(c.NamedTables) == 0 {
		return
	}
	tables := append([]NamedTable(nil), c.NamedTables...)
	sort.SliceStable(tables, func(i, j int) bool {
		if tables[i].File != tables[j].File {
			return tables[i].File < tables[j].File
		}
		return tables[i].Line < tables[j].Line
	})
	for _, t := range tables {
		raw, _ := json.Marshal(t)
		g.note(Disposition{File: t.File, Line: t.Line, Kind: "table", Origin: OriginConfig, Stage: StageLink, Raw: raw,
			Outcome: OutcomeRewritten, Code: CodeBindTableNamed,
			Detail: "no workload references the table; its name, without its role words, is the unit " + t.Unit, Result: t.Unit})
	}
}

// record is the unit record (address contract, role "unit"): a field the document does not give is
// absent.
func (u DeployUnit) record() map[string]any {
	m := map[string]any{"v": 1, "role": "unit"}
	names := make([]map[string]string, 0, len(u.Names))
	for _, n := range u.Names {
		names = append(names, map[string]string{"name": n.Name, "kind": n.Kind})
	}
	if len(names) > 0 {
		m["names"] = names
	}
	if u.Image != "" {
		m["image"] = u.Image
	}
	if u.Build != "" {
		m["build"] = u.Build
	}
	if len(u.Ports) > 0 {
		m["ports"] = u.Ports
	}
	return m
}
