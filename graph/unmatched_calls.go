package graph

import (
	"encoding/json"
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
)

// A call that matches no endpoint of this repository is still a call (spec
// W6). The scan states calls (http_call, calls_endpoint, the methods of a
// declarative client) as a path with no host of its own: the client is based
// elsewhere, or the browser resolves the path against the page. The resolver
// cannot tell, while it reads one file, whether the path is served by a
// controller of this repository (a file resolved later), by a gateway route of
// the repository (`ANY /api/customer/**`), or by somebody else. So such a call
// is queued and settled once every fact of the batch is resolved, in this
// order:
//
//  1. an endpoint of this repository with an owner that serves routes (a
//     route a client file merely names is no owner, and a drop of the
//     precision pass never leaves a target behind);
//  2. for browser code, a gateway route of the service that serves the page,
//     when the path falls under its wildcard or prefix;
//  3. an outbound target: the boundary endpoint (status external, "defined
//     elsewhere") the call names, with the call's method and path in the
//     edge's metadata.unmatched_calls.
//
// Every edge is stated by the call site: the evidence row is the call text at
// the call line, verified at creation.

// pendingCall is one queued call (see above).
type pendingCall struct {
	kind        string // http_call | calls_endpoint
	fromNodeKey string
	fromID      int64
	file        string
	line        int
	method      string
	path        string // as the file writes it
	assertion   string // the evidence assertion JSON
	extractorID string
	// viaEntry: the call is already an edge to the service that serves the
	// page (the web entry point); it is not an outbound call.
	viaEntry bool
	// reference: the base address of the call is a name nothing in the
	// repository binds (W13): the path is the caller's statement "I request
	// METHOD path", never a route of this repository, whatever it serves.
	reference bool
	// addressee is who a reference is addressed to as the code writes it (the
	// literal host, else the name its base address is read from); "" for a call
	// that writes a path only. It is part of the key of the reference (referenceKey).
	addressee string
	// fact is the fact the call came from (ledger).
	fact Fact
}

// pathHasInstanceValue says a path embeds a concrete value (a numeric id, a
// UUID, a token, abc-123): a route written like that is an instance of a
// route, not a route, and no endpoint is named after it. A segment is an
// instance value by isInstanceSegment: version segments (v2, oauth2) are not.
func pathHasInstanceValue(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if isInstanceSegment(seg) {
			return true
		}
	}
	return false
}

// queueCall holds a call until the batch is resolved.
func (g *Graph) queueCall(c pendingCall) {
	g.pendingCalls = append(g.pendingCalls, c)
	if g.rc != nil {
		c.fact = g.rc.fact
		g.pendingCalls[len(g.pendingCalls)-1] = c
		g.rc.queued = true
	}
}

// routeSegments splits a route path into segments, the parameters of every
// spelling as ":name".
func routeSegments(p string) []string {
	p = validate.CanonicalRoutePath(strings.TrimSpace(p))
	p = cutQueryFragment(p)
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(strings.ToLower(p), "/")
}

// sameRoute: same segments, a parameter standing for any segment (":id" and
// ":ownerid" are one route).
func sameRoute(call, route []string) bool {
	if len(call) != len(route) {
		return false
	}
	for i := range route {
		if call[i] != route[i] && !strings.HasPrefix(route[i], ":") && !strings.HasPrefix(call[i], ":") {
			return false
		}
	}
	return true
}

type ownRoute struct {
	key    string
	id     int64
	method string
	segs   []string
}

// ownRoutes lists the endpoints of the domain that something serves: active,
// exposed by a node of a file that serves routes.
func (g *Graph) ownRoutes(domainKey string) []ownRoute {
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "endpoint", Status: "active"})
	if err != nil {
		return nil
	}
	var out []ownRoute
	for _, n := range nodes {
		if !g.endpointServed(n.NodeID) {
			continue
		}
		method, p, ok := strings.Cut(n.Name, " ")
		if !ok {
			continue
		}
		out = append(out, ownRoute{key: n.NodeKey, id: n.NodeID, method: strings.ToUpper(method), segs: routeSegments(p)})
	}
	return out
}

// endpointServed says something that serves routes exposes the endpoint: a
// controller or a route table, not a file that only calls (a client, a page
// script, a test, a declarative client interface).
func (g *Graph) endpointServed(epID int64) bool {
	edges, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: epID, EdgeType: "EXPOSES_ENDPOINT"})
	if err != nil {
		return false
	}
	for _, e := range edges {
		if !e.Active {
			continue
		}
		owner, _ := g.store.GetNodeByKey(e.FromNodeKey)
		if owner == nil {
			continue
		}
		if g.fileServesRoutes(owner.FilePath) {
			return true
		}
	}
	return false
}

// fileServesRoutes: the file is not one the precision pass strips endpoints
// from. A node with no file (declared by an import) is not known to be one.
func (g *Graph) fileServesRoutes(file string) bool {
	if file == "" {
		return true
	}
	if v, ok := g.servesCache[file]; ok {
		return v
	}
	serves := g.decideFileServesRoutes(file)
	if g.servesCache == nil {
		g.servesCache = map[string]bool{}
	}
	g.servesCache[file] = serves
	return serves
}

func (g *Graph) decideFileServesRoutes(file string) bool {
	if isNonRouteSiteFile(file) {
		return false
	}
	if c := g.domainConfig; c != nil {
		for _, d := range c.DeclaredCalls {
			if d.File == file {
				return false
			}
		}
		for _, s := range c.ClientSpecs {
			if s.File == file {
				return false
			}
		}
	}
	if isGatewayConfigFile(file) {
		return true
	}
	if src, ok := g.readSourceForConfig(file); ok && len(src) < maxConfigSourceRead {
		if v, _ := FileServerEvidence(file, src); v == ServerNo {
			return false
		}
	}
	return true
}

// isGatewayConfigFile: a file that holds routes as configuration (Spring Cloud
// Gateway application.yml, nginx.conf, an Envoy or Traefik file, Kong).
func isGatewayConfigFile(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".yml", ".yaml", ".conf", ".json", ".toml", ".properties", ".hcl", ".tf", ".xml":
		return true
	}
	base := strings.ToLower(path.Base(file))
	return base == "caddyfile" || strings.HasPrefix(base, "nginx") || strings.HasPrefix(base, "haproxy")
}

type gatewayRoute struct {
	key     string
	id      int64
	pattern string // `/api/customer/**`
}

// gatewayRoutes lists, per service (by node key), the routes it declares that
// reach more than one path: a `*` pattern (a Spring Cloud Gateway predicate,
// Kong) or a prefix a route table declares without one (an nginx location, an
// Envoy prefix, a Traefik PathPrefix), read as the prefix and what is below it.
func (g *Graph) gatewayRoutes(domainKey string, exposes []store.EdgeRow) map[string][]gatewayRoute {
	services, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service", Status: "active"})
	if err != nil || len(services) == 0 {
		return nil
	}
	prefix := "contract:endpoint:" + domainKey + ":"
	out := map[string][]gatewayRoute{}
	seen := map[string]bool{}
	for _, e := range exposes {
		rest, ok := strings.CutPrefix(e.ToNodeKey, prefix)
		if !ok {
			continue
		}
		method, pattern, ok := strings.Cut(rest, ":")
		if !ok || !strings.EqualFold(method, "any") {
			continue
		}
		owner, _ := g.store.GetNodeByKey(e.FromNodeKey)
		if owner == nil || owner.DomainKey != domainKey || owner.FilePath == "" {
			continue
		}
		star := strings.Contains(pattern, "*")
		if !star {
			if !isGatewayConfigFile(owner.FilePath) || strings.Trim(pattern, "/") == "" || strings.ContainsAny(pattern, ":{}") {
				continue
			}
			pattern = strings.TrimRight(pattern, "/") + "/**"
		}
		svc := serviceOwner(services, owner.FilePath)
		if svc == nil || seen[svc.NodeKey+"\x00"+e.ToNodeKey] {
			continue
		}
		seen[svc.NodeKey+"\x00"+e.ToNodeKey] = true
		id, _ := g.store.GetNodeIDByKey(e.ToNodeKey)
		out[svc.NodeKey] = append(out[svc.NodeKey], gatewayRoute{key: e.ToNodeKey, id: id, pattern: pattern})
	}
	return out
}

func patternsOf(routes []gatewayRoute) []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.pattern)
	}
	return out
}

// linkPendingCalls settles the queued calls (see the file comment).
func (g *Graph) linkPendingCalls(domainKey string, revisionID int64, result *ResolveExtractionsResult) error {
	calls := g.pendingCalls
	g.pendingCalls = nil
	if len(calls) == 0 {
		return nil
	}
	own := g.ownRoutes(domainKey)
	var gateways map[string][]gatewayRoute
	var services []store.NodeRow
	gatewaysLoaded := false

	for _, c := range calls {
		callSegs := routeSegments(c.path)
		method := strings.ToUpper(c.method)
		if method == "" {
			method = "GET"
		}
		epKey, epName := referenceKey(domainKey, method, c.path, c.addressee)

		// 1. an endpoint of this repository that something serves
		var target *ownRoute
		for i := range own {
			r := &own[i]
			if c.reference {
				break
			}
			if (r.method == method || r.method == "ANY") && sameRoute(callSegs, r.segs) {
				target = r
				break
			}
		}
		if target != nil {
			deriv, conf := "linked", 0.80
			if c.kind == "calls_endpoint" {
				deriv, conf = "hard", 0.85
			}
			e, ev, err := g.callEdge(c, revisionID, target.key, target.id, deriv, conf, nil)
			if err != nil {
				return err
			}
			result.EdgesCreated += e
			result.EvidenceCreated += ev
			g.touchEndpoint(target.key)
			g.noteCall(c, OutcomeKept, CodeLinkOwnEndpoint, target.key)
			continue
		}

		// 2. a gateway route of the service that serves the page
		if !c.reference && g.browserCodeFile(c.file) {
			if !gatewaysLoaded {
				gatewaysLoaded = true
				active := true
				exposes, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT", Active: &active})
				gateways = g.gatewayRoutes(domainKey, exposes)
				services, _ = g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service", Status: "active"})
			}
			if svc := serviceOwner(services, c.file); svc != nil {
				var hit *gatewayRoute
				for i, r := range gateways[svc.NodeKey] {
					if gatewayWildcardMatches([]string{strings.ToLower(r.pattern)}, strings.ToLower(extractPathFromURL(c.path))) {
						hit = &gateways[svc.NodeKey][i]
						break
					}
				}
				if hit != nil {
					e, ev, err := g.callEdge(c, revisionID, hit.key, hit.id, "linked", 0.80, nil)
					if err != nil {
						return err
					}
					result.EdgesCreated += e
					result.EvidenceCreated += ev
					g.touchEndpoint(hit.key)
					g.noteCall(c, OutcomeKept, CodeLinkGateway, hit.key)
					continue
				}
			}
		}

		// 3. an outbound call. A relative call from a page already is an edge
		// to the service that serves the page.
		if c.viaEntry {
			g.noteCall(c, OutcomeMerged, CodeCallViaEntry, "")
			continue
		}
		if c.reference && c.addressee == "" {
			// A reference with no addressee has the key of its path alone, and that
			// can be an endpoint this repository exposes: the base address is not
			// this repository's, so the call names none of its endpoints. (A
			// reference with an addressee never has such a key.)
			if n, err := g.store.GetNodeByKey(epKey); err == nil && n != nil && n.Status == "active" {
				g.noteCall(c, OutcomeDropped, CodeCallRefOwnKey, epKey)
				continue
			}
		}
		epID := g.ensureNodeID(domainKey, revisionID, epKey, epName, "")
		if epID == 0 {
			g.noteCall(c, OutcomeDropped, CodeLinkNoNode, epKey)
			continue
		}
		if c.addressee == "" {
			g.mergeBraceEndpointTwin(domainKey, method, c.path, epKey, epID)
		} else {
			g.noteAddressee(epKey, c.addressee)
		}
		g.touchEndpoint(epKey)
		deriv, conf := "linked", 0.80
		if c.kind == "calls_endpoint" {
			deriv, conf = "hard", 0.85
		}
		e, ev, err := g.callEdge(c, revisionID, epKey, epID, deriv, conf, &unmatchedCall{Method: method, Path: strings.TrimSpace(c.path)})
		if err != nil {
			return err
		}
		result.EdgesCreated += e
		result.EvidenceCreated += ev
		code := CodeLinkOutbound
		if c.reference {
			code = CodeCallUnboundBase
		}
		g.noteCall(c, OutcomeKept, code, epKey)
	}
	return nil
}

// noteCall records what became of a queued call.
func (g *Graph) noteCall(c pendingCall, outcome, code, result string) {
	g.note(Disposition{
		File: c.file, Line: c.line, Kind: c.fact.Kind, Origin: originOf(c.fact), Stage: StageLink,
		Raw: rawFact(c.fact), Outcome: outcome, Code: code, Result: result,
	})
}

type unmatchedCall struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// callEdge writes the CALLS_ENDPOINT edge of a queued call and its evidence at
// the call line. With an unmatchedCall the edge's metadata names the call.
func (g *Graph) callEdge(c pendingCall, revisionID int64, toKey string, toID int64, derivation string, conf float64, unmatched *unmatchedCall) (edges, evidence int, err error) {
	edgeKey := c.fromNodeKey + "->" + toKey + ":CALLS_ENDPOINT"
	if _, uerr := g.store.UpsertEdge(store.EdgeRow{
		EdgeKey: edgeKey, FromNodeID: c.fromID, ToNodeID: toID,
		FromNodeKey: c.fromNodeKey, ToNodeKey: toKey,
		EdgeType: "CALLS_ENDPOINT", DerivationKind: derivation, Active: true,
		LastSeenRevisionID: revisionID, Confidence: conf, Freshness: 1.0, TrustScore: conf,
		Metadata: "{}", ValidFromRevisionID: 0,
	}); uerr == nil {
		edges++
	}
	if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
		TargetKind: "edge", SourceKind: "file", FilePath: c.file,
		LineStart: c.line, LineEnd: c.line,
		ExtractorID: c.extractorID, ExtractorVersion: "1.0",
		Confidence: conf, RevisionID: revisionID,
		AssertionKind: "text_contains", Assertion: c.assertion,
	}); err != nil {
		return edges, evidence, err
	}
	evidence++
	if unmatched != nil {
		if err := g.addUnmatchedCall(edgeKey, *unmatched); err != nil {
			return edges, evidence, err
		}
	}
	return edges, evidence, nil
}

// addUnmatchedCall records a call on the edge's metadata.unmatched_calls, once.
func (g *Graph) addUnmatchedCall(edgeKey string, call unmatchedCall) error {
	edge, err := g.store.GetEdgeByKey(edgeKey)
	if err != nil || edge == nil {
		return nil
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(edge.Metadata), &meta)
	var calls []unmatchedCall
	if raw, ok := meta["unmatched_calls"]; ok {
		if b, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(b, &calls)
		}
	}
	for _, c := range calls {
		if c == call {
			return nil
		}
	}
	meta["unmatched_calls"] = append(calls, call)
	buf, err := json.Marshal(meta)
	if err != nil {
		return nil
	}
	return g.store.UpdateEdgeMetadata(edge.EdgeID, string(buf))
}

// ceAssertion is the assertion of a calls_endpoint row: the path as the file
// writes it, and the record of the call (no host: a path is all it names).
func ceAssertion(sub string, rec callAddr) []byte {
	b, _ := json.Marshal(map[string]any{"substring": sub, "addr": rec.record()})
	return b
}

// ceAssertionFor is ceAssertion for the row of a fact: a call derived from an operation defined in another
// file carries what it was derived from, so a later resolve can withdraw it when the definition changes.
func ceAssertionFor(f Fact, sub string, rec callAddr) []byte {
	m := map[string]any{"substring": sub, "addr": rec.record()}
	if strings.HasPrefix(f.Reason, gqlUseReason) {
		m["derived"] = f.Reason
	}
	b, _ := json.Marshal(m)
	return b
}

// declaredCallKey says the call is the route annotation of a declarative
// client: the call is stated by the annotation, so an address that is only a
// property key still names the service the call goes to.
func declaredCallKey(f Fact) bool {
	return f.Origin == configUseOrigin && f.EvidenceText != ""
}

// genericKeyNames are what a property key can start with and still say nothing
// about the service (`service.url`, `api.base-url`).
var genericKeyNames = map[string]bool{
	"service": true, "services": true, "api": true, "server": true, "app": true, "client": true,
	"backend": true, "base": true, "remote": true, "http": true, "rest": true, "url": true, "host": true,
}

// declaredCallKeyService names the service a declarative client's property
// placeholder (`${claims.url}`) stands for, from the key alone.
func declaredCallKeyService(f Fact, base string) (string, bool) {
	if !declaredCallKey(f) || !strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(base), "$"), "{") {
		return "", false
	}
	name, ok := envVarServiceName(base)
	name = strings.ToLower(strings.TrimSpace(name))
	if !ok || len(name) < 3 || genericKeyNames[name] || strings.ContainsAny(name, "${}()[]<>|,;:/ ") {
		return "", false
	}
	return name, true
}

func declaredCallKeyNamed(f Fact, base string) bool {
	_, ok := declaredCallKeyService(f, base)
	return ok
}
