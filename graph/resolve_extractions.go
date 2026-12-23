package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/alexdx2/chronicle-core/manifest"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/addrname"
	"github.com/alexdx2/chronicle-core/deps"
	"github.com/alexdx2/chronicle-core/extract/structural"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
	"github.com/alexdx2/chronicle-core/verify"
)

// Fact represents a single extracted observation from a source file.
type Fact struct {
	ProducerCandidate bool     `json:"producer_candidate,omitempty"`
	Kind              string   `json:"kind"`                 // import, call, decorator, http_call, dependency, model, enum, model_relation, endpoint, produces, consumes, flow, declares, parent
	FromFile          string   `json:"from_file,omitempty"`  // source file (usually implicit from extraction context)
	From              string   `json:"from,omitempty"`       // source entity name/identifier
	FromType          string   `json:"from_type,omitempty"`  // node type of source: controller, provider, module, repository, service
	To                string   `json:"to"`                   // target module/service/entity
	ToType            string   `json:"to_type,omitempty"`    // node type of target: controller, provider, module, model, enum, topic, endpoint
	Symbols           []string `json:"symbols,omitempty"`    // imported symbols
	Method            string   `json:"method,omitempty"`     // HTTP method or called method name
	Object            string   `json:"object,omitempty"`     // callee object
	Decorator         string   `json:"decorator,omitempty"`  // decorator name
	Target            string   `json:"target,omitempty"`     // URL or target identifier
	Transport         string   `json:"transport,omitempty"`  // transport mechanism: "queue", "local", "kafka", etc.
	Confidence        float64  `json:"confidence,omitempty"` // agent confidence [0,1]
	Origin            string   `json:"origin,omitempty"`     // fact provenance: "ast", "ast+llm", or "" (llm default) — set by unionFacts
	Note              string   `json:"note,omitempty"`       // agent uncertainty/note
	// ConfigSymbol is, for a config-use fact, the symbol the config table
	// resolves when the anchor text is not that symbol itself
	// (`CreateClient("billing")` is the anchor, Configuration["Services:BillingApi"] the symbol).
	ConfigSymbol string `json:"-"`
	// EvidenceText, when set, is what the file must contain to vouch for a
	// channel fact whose name is composed (a Debezium topic is prefix + table).
	EvidenceText string `json:"-"`
	// InFilePath and PrefixSites are set on an endpoint whose path the
	// route-prefix pass joined to a prefix declared elsewhere: InFilePath is
	// the path the file itself shows (what the file's evidence asserts),
	// PrefixSites the places that declare the prefix (route_prefixes.go).
	InFilePath  string       `json:"-"`
	PrefixSites []PrefixSite `json:"-"`
	// ComposedRoute marks an endpoint the config pass composed from several
	// declarations (route_endpoints.go): the file's own prefixes (context path,
	// application path) still apply to the in-file path it states.
	ComposedRoute bool `json:"-"`
	// Addr is the record of an endpoint the route composer made: the path the route site writes and what the
	// layers in front of it add (address contract v1, role "endpoint"); nil for an endpoint that did not pass
	// through the composer.
	Addr *EndpointAddr `json:"-"`
	// site is the request sink the fact was matched to or made from (calls.go).
	site      *CallSite
	Reason    string `json:"reason,omitempty"`    // reason for relationship (e.g. parent container justification)
	Section   string `json:"section,omitempty"`   // manifest section for "dependency" facts: dependencies|optionalDependencies|peerDependencies|devDependencies (default "dependencies")
	Version   string `json:"version,omitempty"`   // dependency version as written in the manifest
	Ecosystem string `json:"ecosystem,omitempty"` // npm | nuget | go | python | maven | gradle
	Line      int    `json:"line,omitempty"`      // line cited by the model or the dependencies pass
	Key       string `json:"key,omitempty"`       // mount fact: the config or env key the path is read from
	// UnitKind is, on a deps-pass declares_service of a workspace unit, what
	// the unit is: "app", "worker" or "library".
	UnitKind string `json:"unit_kind,omitempty"`
	Text     string `json:"text,omitempty"` // manifest text on that line, the manifest_line assertion's anchor
	// Flow-specific fields
	FlowName string   `json:"flow_name,omitempty"` // use case name (e.g. "Tom attacks Jerry")
	Trigger  string   `json:"trigger,omitempty"`   // what triggers this flow (endpoint, event, cron)
	Steps    []string `json:"steps,omitempty"`     // ordered list of steps in the flow
	Requires []string `json:"requires,omitempty"`  // services/models this flow depends on
}

// frameworkInjectDenylist contains NestJS/Node framework plumbing names that
// should never become provider nodes or INJECTS edges. These are runtime
// tokens injected via @InjectQueue(), EventEmitter2, etc. — not application
// services. Add entries in lowercase; matching is case-insensitive.
var frameworkInjectDenylist = map[string]bool{
	"queue":         true, // Bull/BullMQ @InjectQueue token
	"eventemitter2": true, // NestJS event emitter adapter
	// .NET framework plumbing — runtime infrastructure, never application services.
	"ihubcontext":          true, // SignalR push handle (the hub itself is resolved via IHubContext<XHub> type arg)
	"iservicescopefactory": true,
	"ilogger":              true,
	"iconfiguration":       true,
	"ihttpcontextaccessor": true,
	"dbcontextoptions":     true,
}

// ResolveOptions controls obligation gating before resolve.
type ResolveOptions struct {
	AllowDegraded bool `json:"allow_degraded"`
	// IncludeDevDeps mirrors the domain's manifest scan.include_dev_deps
	// (SQ-Contract 2 axis 1 section policy): when false (default), "dependency"
	// facts whose section is devDependencies are skipped entirely. The caller
	// (mcpserver) reads this off the loaded chronicle.domain.yaml the same way
	// discovery reads scan.include/exclude, then passes just the bool through
	// — the resolver has no other use for the manifest today, so it doesn't
	// need the whole object.
	IncludeDevDeps bool `json:"include_dev_deps"`

	// Deterministic switches the resolver from "an agent told us this" to
	// "the structural extractor read this out of the file" (lazy-scan spec
	// §2.6, §3). It changes three things and nothing else:
	//
	//  1. every evidence row the resolver writes FOR A FILE is stamped
	//     source_kind "ast", extractor_id ExtractorID (default
	//     "chronicle-structural") and extractor_version ExtractorVersion.
	//     Evidence the post-passes derive from the graph keeps its own
	//     identity;
	//  2. certainty follows construction: a fact whose target is fixed by
	//     the source text (an import specifier, a declaration, a route, a
	//     schema model) keeps derivation_kind "hard"; a link whose target
	//     the resolver picked by looking a NAME up among candidate nodes
	//     gets "inferred" and detNameMatchConfidence;
	//  3. a name lookup that returns 0 or more than 1 candidate writes NO
	//     edge and mints no node — it is recorded on the extraction row
	//     instead (see ResolveExtractionsResult.UnresolvedCount).
	//
	// Off (the default), the resolver behaves exactly as it always has.
	Deterministic bool `json:"deterministic,omitempty"`

	// ExtractorVersion is the structural extractor's rules-pack version,
	// stamped on every evidence row a deterministic resolve writes. Required
	// in spirit (spec: "every ast row carries the rules-pack version");
	// empty falls back to the legacy "1.0" so evidence validation still
	// passes rather than failing the whole resolve.
	ExtractorVersion string `json:"extractor_version,omitempty"`

	// ExtractorID is the evidence identity a deterministic resolve stamps —
	// who read the file. Empty defaults to detDefaultExtractorID
	// ("chronicle-structural"); the structural pass passes its own.
	ExtractorID string `json:"extractor_id,omitempty"`

	// ExtractionRole narrows the resolve to the scan_extractions rows of one
	// writer (store.StructuralExtractionRole, say). Empty = every row on the
	// revision, which is what a scan means.
	//
	// It exists because two writers can now share a revision: the structural
	// phase resolves on the revision the refresh or the scan already opened.
	// Unscoped, a deterministic resolve would build the graph out of an
	// agent's facts it never read and then mark that agent's rows resolved.
	ExtractionRole string `json:"extraction_role,omitempty"`

	// RepairFileNodes runs the source file identity repair (repairFileNodes)
	// before the facts resolve. It probes the checked-out commit for the path
	// of every code node, so only the resolves that judge the whole domain ask
	// for it: the plain full resolve (ResolveExtractions), a structural sweep,
	// the resolve of `scan --full` (headless.RunInput.FullScan) and the one that
	// closes an MCP full scan (the active scan run in phase2_resolve). Not the
	// other resolves of a scan, a refresh, `chronicle extract`, an MCP update or
	// an incremental snapshot build.
	RepairFileNodes bool `json:"repair_file_nodes,omitempty"`

	// DerivedPasses controls the post-resolve passes that derive knowledge
	// from the whole GRAPH rather than from the files just read — service
	// containment, contains conflicts and cycles, graph hygiene, flow
	// derivation, the quality report. nil means true, which is what a scan
	// wants: it has just rebuilt everything, so everything derived from it is
	// due a rebuild.
	//
	// A per-commit structural refresh sets it false. Those passes cost time
	// proportional to the DOMAIN, not to the diff — measured live on
	// okeep/auto: 16.0 s for a one-file commit, against ~0.2 s of parsing —
	// and re-deriving the whole domain's flows because one file gained an
	// import is work nobody asked for. Fact resolution, module-edge repair and
	// external-endpoint materialisation still run: those follow the files.
	DerivedPasses *bool `json:"derived_passes,omitempty"`
}

// derivedPassesOn reports whether the graph-wide post-passes should run.
// Absent means yes — the field exists to let one caller opt out, not to make
// every existing caller opt in.
func (o ResolveOptions) derivedPassesOn() bool {
	return o.DerivedPasses == nil || *o.DerivedPasses
}

// ResolveExtractionsResult is returned by ResolveExtractions.
type ResolveExtractionsResult struct {
	FilesProcessed       int               `json:"files_processed"`
	ExtractionsResolved  int               `json:"extractions_resolved"`
	NodesCreated         int               `json:"nodes_created"`
	EdgesCreated         int               `json:"edges_created"`
	EvidenceCreated      int               `json:"evidence_created"`
	UnsupportedEndpoints int               `json:"unsupported_endpoints,omitempty"`
	Hygiene              GraphHygieneStats `json:"hygiene"`
	QualityWarnings      []QualityWarning  `json:"quality_warnings,omitempty"`
	Unresolved           []UnresolvedRef   `json:"unresolved,omitempty"`
	Degraded             bool              `json:"degraded,omitempty"`
	DegradedFiles        []string          `json:"degraded_files,omitempty"`

	// UnresolvedCount is how many name lookups a deterministic resolve
	// refused (0 or >1 candidates → no edge). Zero in legacy mode.
	//
	// Named UnresolvedCount, not Unresolved: this struct already carries
	// Unresolved []UnresolvedRef and renaming that would break every caller
	// that reads it. Each refusal is ALSO appended there, with the candidate
	// count in Reason, so nothing is only a number.
	UnresolvedCount int `json:"unresolved_count,omitempty"`

	// UnresolvedRequires counts the names traced flows listed under requires
	// that matched no node of the domain (or matched several). Each is also in
	// Unresolved with kind "flow_requires".
	UnresolvedRequires int `json:"unresolved_requires,omitempty"`

	// EvidenceIDsByFile lists the node AND edge evidence rows this resolve
	// created (or re-observed), keyed by the file path of the extraction
	// being resolved when the row was written. The caller supersedes the
	// evidence it is NOT handed back for those files. Nil in legacy mode.
	EvidenceIDsByFile map[string][]int64 `json:"evidence_ids_by_file,omitempty"`
}

func (r *ResolveExtractionsResult) addUnresolvedRequires(refs []UnresolvedRef) {
	r.UnresolvedRequires += len(refs)
	r.Unresolved = append(r.Unresolved, refs...)
}

// UnresolvedRef is a reference that couldn't be automatically resolved.
type UnresolvedRef struct {
	FromFile string `json:"from_file"`
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	Reason   string `json:"reason"`
	// Code is the ledger reason code of the refusal ("" = the generic one).
	Code string `json:"-"`
}

// UnmatchedHTTPCall represents an http_call that created a CALLS_SERVICE edge
// but couldn't be matched to a specific endpoint. Presented to the LLM
// in the endpoint_reconcile phase so it can emit calls_endpoint facts.
type UnmatchedHTTPCall struct {
	FromNodeKey string `json:"from_node_key"` // the client node
	FromName    string `json:"from_name"`     // human-readable name
	FromFile    string `json:"from_file"`     // source file
	TargetHost  string `json:"target_host"`   // e.g. "tom-api"
	TargetURL   string `json:"target_url"`    // full URL from fact
	Method      string `json:"method"`        // HTTP method
	Path        string `json:"path"`          // extracted path from URL
	// Endpoints is the NARROW candidate set: only endpoints exposed by
	// controller(s) whose own directory matches TargetHost (Task 9 — the
	// domain's full endpoint list used to be stamped here on every item,
	// which blew up endpoint_reconcile payloads to O(endpoints × unmatched)
	// — 422KB in the field. The full domain list is still available, once,
	// on the surrounding action payload's KnownEndpoints sibling field.
	Endpoints []string `json:"known_endpoints"`
}

// controllerHostToken recovers the directory-based host token a controller
// node key implies: "code:controller:domain:tom-api/src/tom.controller" →
// "tom-api" → flattened. This codebase's fixtures (and the real repos it
// scans) name each service's top-level directory after its network
// hostname, so this is enough to tell which controller(s) belong to an
// unmatched call's target service without a separate topology edge.
func controllerHostToken(controllerNodeKey string) string {
	parts := strings.SplitN(controllerNodeKey, ":", 4)
	if len(parts) < 4 {
		return ""
	}
	path := parts[3]
	if idx := strings.Index(path, "/"); idx >= 0 {
		path = path[:idx]
	}
	return flattenName(path)
}

// narrowEndpointsForHost returns the endpoints exposed by controllers whose
// directory token matches an unmatched call's target host — the narrow,
// per-item candidate set (Task 9). Returns nil when no controller directory
// matches; the domain's full endpoint list is still reachable once via
// ActionPayload.KnownEndpoints, so an empty per-item list doesn't lose
// context, it just stops repeating it on every item.
func narrowEndpointsForHost(host string, controllerEndpoints map[string][]string) []string {
	hostToken := flattenName(host)
	if hostToken == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for ctrlKey, eps := range controllerEndpoints {
		if controllerHostToken(ctrlKey) != hostToken {
			continue
		}
		for _, ep := range eps {
			if !seen[ep] {
				seen[ep] = true
				out = append(out, ep)
			}
		}
	}
	sort.Strings(out)
	return out
}

// FindUnmatchedHTTPCalls identifies http_call edges that have CALLS_SERVICE
// but no corresponding CALLS_ENDPOINT. For each, it finds the narrow set of
// candidate endpoints on the target service so the LLM can match them. The
// second return value is the full domain endpoint list, meant to be attached
// ONCE to the surrounding action payload (not repeated per item).
func (g *Graph) FindUnmatchedHTTPCalls(domainKey string) ([]UnmatchedHTTPCall, []string) {
	// Get all CALLS_SERVICE edges (from http_call facts)
	callsServiceEdges, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
	// Get all CALLS_ENDPOINT edges
	callsEndpointEdges, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT"})

	// Build set of from_node_keys that already have CALLS_ENDPOINT
	hasEndpoint := map[string]bool{}
	for _, e := range callsEndpointEdges {
		hasEndpoint[e.FromNodeKey] = true
	}

	// Get all endpoints in this domain
	endpointNodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "endpoint"})

	// Group endpoints by service: find which service exposes which endpoints,
	// scoped to THIS domain. EdgeFilter has no Domain axis, so
	// ListEdges(EdgeType:"EXPOSES_ENDPOINT") spans EVERY domain in the shared
	// store — multi-domain manifests scan domains sequentially into the same
	// .depbot/chronicle.db (testdata/manifest/multi_domain.yaml), so an
	// unscoped read here lets domain B's narrow candidate set pick up domain
	// A's controllers whenever their directory names happen to collide
	// (controllerHostToken only looks at the path segment). Filter both
	// edge endpoints by their node's DomainKey — the same axis
	// ownHostsForDomain already scopes its NodeFilter reads by — rather than
	// re-parsing the domain out of the node key string.
	exposeEdges, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT"})
	// Map: service controller key → endpoint names
	controllerEndpoints := map[string][]string{}
	for _, e := range exposeEdges {
		ctrlNode, _ := g.store.GetNodeByKey(e.FromNodeKey)
		if ctrlNode == nil || ctrlNode.DomainKey != domainKey {
			continue
		}
		epNode, _ := g.store.GetNodeByKey(e.ToNodeKey)
		if epNode != nil && epNode.DomainKey == domainKey {
			controllerEndpoints[e.FromNodeKey] = append(controllerEndpoints[e.FromNodeKey], epNode.Name)
		}
	}

	// Build flat list of all endpoint names in the domain — attached ONCE to
	// the action payload (ActionPayload.KnownEndpoints), not per item.
	allEndpoints := make([]string, 0, len(endpointNodes))
	for _, ep := range endpointNodes {
		allEndpoints = append(allEndpoints, ep.Name)
	}
	sort.Strings(allEndpoints)

	var result []UnmatchedHTTPCall
	for _, e := range callsServiceEdges {
		if hasEndpoint[e.FromNodeKey] {
			continue // already matched
		}
		fromNode, _ := g.store.GetNodeByKey(e.FromNodeKey)
		if fromNode == nil {
			continue
		}
		// callsServiceEdges spans every domain in the shared store (same
		// EdgeFilter gap as EXPOSES_ENDPOINT above) — without this check a
		// domain-B reconcile would surface domain-A's unmatched calls
		// wholesale, and a calls_endpoint fact against one would mint its
		// contract:endpoint node under domain B (normalizeEndpointKey uses
		// the CURRENT domainKey, not the call's origin domain).
		if fromNode.DomainKey != domainKey {
			continue
		}
		// Extract host from the target service key
		parts := strings.SplitN(e.ToNodeKey, ":", 4)
		host := ""
		if len(parts) >= 4 {
			host = parts[3]
		}

		targetURL, method := g.httpCallAddress(e.EdgeID)
		// calls_service noise: an unresolved service-locator string like
		// "SupportOutbox" has no URL shape at all (no scheme, no slash, no
		// dot) — it's not an HTTP call and doesn't belong in HTTP reconcile.
		if !looksURLShaped(targetURL) {
			continue
		}
		path := extractPathFromURL(targetURL)

		result = append(result, UnmatchedHTTPCall{
			FromNodeKey: e.FromNodeKey,
			FromName:    fromNode.Name,
			FromFile:    fromNode.FilePath,
			TargetHost:  host,
			TargetURL:   targetURL,
			Method:      method,
			Path:        path,
			Endpoints:   narrowEndpointsForHost(host, controllerEndpoints),
		})
	}
	return result, allEndpoints
}

// httpCallAddress reads the stored URL and method of a CALLS_SERVICE edge.
func (g *Graph) httpCallAddress(edgeID int64) (string, string) {
	// Find evidence to get original URL and method. The http_call handler
	// (resolveOneFact) already writes the fact's method into the same
	// evidence assertion JSON as "method" — that's the simplest honest
	// source (no edge-metadata read-modify-write needed): read it back
	// here instead of hardcoding "GET". Default to "GET" only when no
	// evidence carried a method at all (e.g. an older/degraded fact).
	evidence, _ := g.store.ListEvidenceByEdge(edgeID)
	targetURL := ""
	method := ""
	for _, ev := range evidence {
		var assertion map[string]any
		if json.Unmarshal([]byte(ev.Assertion), &assertion) == nil {
			// "url" carries the full resolved URL; "substring" is only the
			// path since assertions assert source-literal text.
			if u, ok := assertion["url"].(string); ok && u != "" {
				targetURL = u
			} else if sub, ok := assertion["substring"].(string); ok {
				targetURL = sub
			}
			if m, ok := assertion["method"].(string); ok && m != "" {
				method = m
			}
		}
	}
	if method == "" {
		method = "GET"
	}
	return targetURL, method
}

// LocalHTTPCallCoverage measures whether the graph linked calls to its own
// services to an exposed endpoint. Calls to other systems are counted separately.
func (g *Graph) LocalHTTPCallCoverage(domainKey string) (local, unmatched, other int) {
	active := true
	calls, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE", Active: &active})
	exposes, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "EXPOSES_ENDPOINT", Active: &active})
	endpoints, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CALLS_ENDPOINT", Active: &active})
	exposed := map[string]bool{}
	for _, e := range exposes {
		if owner, _ := g.store.GetNodeByKey(e.FromNodeKey); owner != nil && owner.DomainKey == domainKey {
			exposed[e.ToNodeKey] = true
		}
	}
	wildcards := g.gatewayWildcards(domainKey, exposes)
	linked := make(map[string][]httpEndpointLink)
	for _, e := range endpoints {
		if exposed[e.ToNodeKey] {
			linked[e.FromNodeKey] = append(linked[e.FromNodeKey], httpEndpointLink{e.ToNodeKey, g.httpCallSites(e.EdgeID, true)})
		}
	}
	for _, e := range calls {
		if from, _ := g.store.GetNodeByKey(e.FromNodeKey); from == nil || from.DomainKey != domainKey {
			continue
		}
		to, _ := g.store.GetNodeByKey(e.ToNodeKey)
		for _, call := range g.httpCallSites(e.EdgeID, false) {
			if to == nil || to.NodeType != "service" || to.DomainKey != domainKey {
				other++
				continue
			}
			if extractPathFromURL(call.address) == "" {
				continue
			}
			local++
			if !httpCallLinked(domainKey, call, linked[e.FromNodeKey]) && !gatewayWildcardMatches(wildcards[to.NodeKey], extractPathFromURL(call.address)) {
				unmatched++
			}
		}
	}
	return local, unmatched, other
}

// gatewayWildcards lists, per service, the ANY patterns it exposes that reach
// more than one path (a gateway route `/api/customer/**`, an nginx or Envoy
// prefix). The endpoint belongs to the service that owns the file declaring it.
func (g *Graph) gatewayWildcards(domainKey string, exposes []store.EdgeRow) map[string][]string {
	routes := g.gatewayRoutes(domainKey, exposes)
	if len(routes) == 0 {
		return nil
	}
	out := map[string][]string{}
	for svc, rs := range routes {
		out[svc] = patternsOf(rs)
	}
	return out
}

// gatewayWildcardMatches reports whether a call path is served by one of the
// wildcard patterns: `**` takes any number of segments, `*` and `{name}` one.
func gatewayWildcardMatches(patterns []string, callPath string) bool {
	call := strings.Split(strings.Trim(callPath, "/"), "/")
	for _, pattern := range patterns {
		if gatewayPatternMatches(strings.Split(strings.Trim(pattern, "/"), "/"), call) {
			return true
		}
	}
	return false
}

func gatewayPatternMatches(pattern, call []string) bool {
	for i, seg := range pattern {
		if seg == "**" {
			return true
		}
		if i >= len(call) {
			return false
		}
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			continue
		}
		if ok, _ := path.Match(seg, call[i]); !ok {
			return false
		}
	}
	return len(pattern) == len(call)
}

type httpCallSite struct {
	address, method, file string
	line                  int
}

type httpEndpointLink struct {
	key   string
	calls []httpCallSite
}

func (g *Graph) httpCallSites(edgeID int64, requireURL bool) []httpCallSite {
	evidence, _ := g.store.ListEvidenceByEdge(edgeID)
	seen := make(map[httpCallSite]bool)
	var calls []httpCallSite
	for _, ev := range evidence {
		if ev.EvidencePolarity != "positive" || ev.EvidenceStatus != "valid" && ev.EvidenceStatus != "revalidated" || ev.ASTRule == store.ConfigValueRule ||
			ev.SourceKind == "synthetic" || store.VerificationRefutes(ev.VerificationStatus) {
			continue
		}
		var assertion struct {
			URL, Substring, Method, Config string
		}
		if json.Unmarshal([]byte(ev.Assertion), &assertion) != nil || assertion.Config != "" {
			continue
		}
		address := assertion.URL
		if address == "" {
			if requireURL {
				continue
			}
			address = assertion.Substring
		}
		if !looksURLShaped(address) {
			continue
		}
		method := strings.ToUpper(assertion.Method)
		if method == "" {
			method = "GET"
		}
		call := httpCallSite{address: address, method: method, file: ev.FilePath, line: ev.LineStart}
		if !seen[call] {
			seen[call] = true
			calls = append(calls, call)
		}
	}
	return calls
}

func httpCallLinked(domainKey string, call httpCallSite, endpoints []httpEndpointLink) bool {
	key, _ := normalizeEndpointKey(domainKey, call.method, extractPathFromURL(call.address))
	for _, endpoint := range endpoints {
		for _, linked := range endpoint.calls {
			if call.address == linked.address && call.method == linked.method && call.file == linked.file &&
				(call.line == linked.line || call.line == 0 || linked.line == 0) {
				return true
			}
		}
		if len(endpoint.calls) == 0 && matchesLinkedRoute(key, endpoint.key) {
			return true
		}
	}
	return false
}

// Reconciled and older links can name a route without carrying the call URL.
// Match their route and method, including whole-segment route parameters.
func matchesLinkedRoute(callKey, routeKey string) bool {
	call, route := strings.Split(callKey, "/"), strings.Split(routeKey, "/")
	if len(call) != len(route) {
		return false
	}
	for i, part := range route {
		if part != call[i] && !(strings.HasPrefix(part, ":") && call[i] != "") {
			return false
		}
	}
	return true
}

// finalizeObligationsBeforeResolve enforces the obligation gate before graph resolve.
// When allowDegraded is true, open obligations for files that already have extractions
// are marked skipped so interactive scans can proceed to resolve.
func (g *Graph) finalizeObligationsBeforeResolve(domainKey string, revisionID int64, allowDegraded bool) ([]string, error) {
	// An obligation claimed five times is not owed any more (the sweep every claim and peek runs): it is not what
	// keeps the gate closed.
	g.store.SkipExhaustedObligations(revisionID, "")
	openObligations, err := g.store.ListOpenObligations(revisionID)
	if err != nil {
		return nil, fmt.Errorf("finalize obligations: %w", err)
	}
	if len(openObligations) == 0 {
		return nil, nil
	}

	if !allowDegraded {
		total, _ := g.store.ListAllObligations(revisionID)
		open := 0
		satisfied := 0
		for _, o := range total {
			switch o.Status {
			case "satisfied":
				satisfied++
			case "open":
				open++
			}
		}
		return nil, fmt.Errorf("scan incomplete: %d/%d obligations completed (%d still open). Complete all obligations before resolving", satisfied, len(total), open)
	}

	extractions, err := g.store.ListUnresolvedExtractions(revisionID, domainKey)
	if err != nil {
		return nil, fmt.Errorf("finalize obligations: %w", err)
	}
	filesWithExtraction := make(map[string]bool)
	for _, ext := range extractions {
		filesWithExtraction[ext.FilePath] = true
	}

	var degradedFiles []string
	degradedSet := make(map[string]bool)
	for _, ob := range openObligations {
		if !filesWithExtraction[ob.TargetKey] {
			continue
		}
		if err := g.store.MarkObligationFailed(ob.ObligationID, "degraded_resolve: extraction present"); err != nil {
			return nil, err
		}
		if !degradedSet[ob.TargetKey] {
			degradedSet[ob.TargetKey] = true
			degradedFiles = append(degradedFiles, ob.TargetKey)
		}
	}

	remaining, _ := g.store.ListOpenObligations(revisionID)
	if len(remaining) > 0 {
		return nil, fmt.Errorf("scan incomplete: %d obligations still open with no extraction", len(remaining))
	}
	return degradedFiles, nil
}

// ResolveExtractions takes all pending extractions and builds the graph.
// Creates nodes, edges, and evidence from the collected facts.
func (g *Graph) ResolveExtractions(domainKey string, revisionID int64) (*ResolveExtractionsResult, error) {
	return g.ResolveExtractionsWithOptions(domainKey, revisionID, ResolveOptions{RepairFileNodes: true})
}

// tryBeginResolve acquires the per-revision resolve guard. On success it
// returns a release func; when a resolve is already running for the same
// domain+revision it returns an actionable error instead of racing.
func (g *Graph) tryBeginResolve(domainKey string, revisionID int64) (func(), error) {
	if g.resolveInFlight == nil {
		g.resolveInFlight = &sync.Map{}
	}
	key := fmt.Sprintf("%s:%d", domainKey, revisionID)
	if _, loaded := g.resolveInFlight.LoadOrStore(key, true); loaded {
		return nil, fmt.Errorf("resolve already in progress for %s revision %d — a previous chronicle_resolve_extractions call is still running (it can outlive your client's tool timeout). Poll chronicle_scan_pool_status until the phase advances instead of retrying", domainKey, revisionID)
	}
	return func() { g.resolveInFlight.Delete(key) }, nil
}

// testHookResolveInTx is called (when set, tests only) with the InTx state of the resolve body's store.
var testHookResolveInTx func(bool)

// ResolveExtractionsWithOptions builds the graph inside a single transaction,
// optionally allowing degraded resolve when each file has at least one
// extraction (interactive agent mode).
func (g *Graph) ResolveExtractionsWithOptions(domainKey string, revisionID int64, opts ResolveOptions) (*ResolveExtractionsResult, error) {
	if g.store.InTx() {
		return g.resolveExtractionsInTx(domainKey, revisionID, opts)
	}
	release, err := g.tryBeginResolve(domainKey, revisionID)
	if err != nil {
		return nil, err
	}
	defer release()
	var result *ResolveExtractionsResult
	err = g.store.WithTx(func(tx *store.Store) error {
		g2 := *g
		g2.store = tx
		r, err := g2.resolveExtractionsInTx(domainKey, revisionID, opts)
		result = r
		return err
	})
	return result, err
}

func (g *Graph) resolveExtractionsInTx(domainKey string, revisionID int64, opts ResolveOptions) (*ResolveExtractionsResult, error) {
	if testHookResolveInTx != nil {
		testHookResolveInTx(g.store.InTx())
	}
	// Deterministic mode is state for the duration of this pass only.
	defer g.detBegin(opts)()
	// The obligation gate answers "did every agent finish the file it was
	// given?" — a question a deterministic resolve does not ask anyone. It
	// also cannot pass it: the structural phase resolves on the revision the
	// refresh's verification phase opened, whose verify_file obligations are
	// open by design and are not the phase's to satisfy, fail or skip.
	var degradedFiles []string
	if !opts.Deterministic {
		var err error
		degradedFiles, err = g.finalizeObligationsBeforeResolve(domainKey, revisionID, opts.AllowDegraded)
		if err != nil {
			return nil, err
		}
	}

	var rawExtractions []store.ExtractionRow
	var err error
	var adoptedIDs []int64 // rows of other revisions this resolve takes over
	var wantBlob map[string]string
	if opts.ExtractionRole == "" {
		// A scan's resolve uses its own revision's readings plus readings of
		// other revisions made from exactly the content now in the tree (an
		// interrupted run resumed under a new revision). Revision numbers say
		// nothing about which tree a reading belongs to — only the blob does.
		wantBlob, err = g.currentBlobsOfExtractedFiles(domainKey)
		if err == nil {
			rawExtractions, err = g.store.ListResolvableExtractions(revisionID, domainKey, wantBlob)
		}
		for _, r := range rawExtractions {
			if r.RevisionID != revisionID {
				adoptedIDs = append(adoptedIDs, r.ExtractionID)
			}
		}
	} else {
		rawExtractions, err = g.store.ListUnresolvedExtractionsByRole(revisionID, domainKey, opts.ExtractionRole)
	}
	if err != nil {
		return nil, fmt.Errorf("ResolveExtractions: %w", err)
	}

	// Merge voted extractions before resolving
	extractions := mergeVotedExtractions(rawExtractions)

	// Two files that differ only in their extension: the one the fixed rule
	// prefers holds the plain key before any node is named, and the files that
	// import the stem without an extension are read again, so that the import
	// lands on the file that holds it.
	var stemDisplaced []displacedNode
	stemImporters := map[string]bool{}
	{
		have := map[string]bool{}
		held := make([]string, 0, len(extractions))
		for _, e := range extractions {
			have[e.FilePath] = true
			held = append(held, e.FilePath)
		}
		sort.Strings(held)
		displaced, err := g.settleStemKeys(domainKey, held, true, revisionID)
		if err != nil {
			return nil, fmt.Errorf("ResolveExtractions: settle stem keys: %w", err)
		}
		if len(displaced) > 0 {
			stemDisplaced = displaced
			readings := g.importerReadings(domainKey, displaced, have, opts.ExtractionRole)
			for _, r := range readings {
				stemImporters[r.FilePath] = true
			}
			extractions = append(extractions, readings...)
		}
		// A file that is back after a deletion: the edges other files state
		// into it went inactive with its node, and those files are not read
		// again unless they are read here.
		extractions = append(extractions, g.restoredFileReaders(domainKey, held, have, opts.ExtractionRole)...)
	}

	result := &ResolveExtractionsResult{
		FilesProcessed: len(extractions),
		Degraded:       len(degradedFiles) > 0,
		DegradedFiles:  degradedFiles,
	}
	g.pendingExtEndpoints = nil
	g.pendingCalls, g.servesCache = nil, nil
	g.ownDefaults = map[string]EnvBinding{}
	g.batchFiles = map[string]bool{}
	for _, e := range extractions {
		g.batchFiles[e.FilePath] = true
	}
	g.evidenceErr = nil
	g.ensuredNodeIDs = map[int64]bool{}
	g.infraNodes, g.infraLoaded = nil, false
	g.ownServices = nil
	defer func() { g.ensuredNodeIDs = nil; g.infraNodes, g.infraLoaded = nil, false; g.ownServices = nil }()

	// Collect all facts across all files
	var allFiles []fileFacts
	g.fileModels = map[string]string{}
	// A scan's own resolve holds model readings; a role-scoped or deterministic
	// one (the structural phase, the manifest pass) holds none.
	defer g.fileTypesBegin(!opts.Deterministic && opts.ExtractionRole == "",
		opts.ExtractionRole == store.StructuralExtractionRole)()
	defer func() { g.fileModels, g.currentModel = nil, "" }()

	for _, ext := range extractions {
		normalized := normalizeFacts(ext.FactsJSON)
		var facts []Fact
		if err := json.Unmarshal([]byte(normalized), &facts); err != nil {
			result.Unresolved = append(result.Unresolved, UnresolvedRef{
				FromFile: ext.FilePath,
				Kind:     "parse_error",
				Target:   "",
				Reason:   "invalid facts JSON: " + err.Error(),
			})
			continue
		}
		if m := extractionModel(ext.Metadata); m != "" {
			g.fileModels[ext.FilePath] = m
		}
		allFiles = append(allFiles, fileFacts{extractionID: ext.ExtractionID, filePath: ext.FilePath, fromType: ext.FromType, facts: facts})
		// What the reading itself states, before any pass adds facts to the file.
		g.noteOwnReading(ext.FilePath, g.fileStatedType(ext.FromType, facts))
	}

	// Phase 1: Discover all entities mentioned across all files
	// Build a set of known entity names for resolution. It is a full ListNodes
	// sweep of the graph, so a resolve that runs on every commit skips it —
	// resolveOneFact does not read the set (see its signature), and the passes
	// that would are the ones DerivedPasses turns off.
	var knownEntities map[string]bool
	if opts.derivedPassesOn() {
		knownEntities = g.collectKnownEntities(allFiles)
	}

	// Sort: files with endpoints first (they expose endpoints that others call)
	sort.SliceStable(allFiles, func(i, j int) bool {
		return fileTypeOrderFromFacts(allFiles[i].facts) < fileTypeOrderFromFacts(allFiles[j].facts)
	})

	// Index all scanned files (including type_only / empty facts) for class-name
	// resolution. Whoever is resolving indexes their OWN rows: a scan must not
	// see the structural phase's standing rows (they are another writer's
	// account of the same files), and the phase already asked for its own by
	// role. The index decides which file a class name means, so mixing two
	// writers' file sets there is how one writer's ordering changes the other's
	// edges.
	var allScanned []store.ExtractionRow
	if opts.ExtractionRole != "" {
		// Every revision, not just this one. A role-scoped writer keeps a
		// STANDING row per file — the structural phase replaces its answer and
		// re-points it at whatever revision last touched the file — so asking
		// for one revision returns only the files this run looked at, and the
		// index has never heard of the rest of the repo. An import of a file
		// structured three commits ago then fell through to class-name
		// inference and minted a second, mistyped node for a path that already
		// had one: `code:provider:d:src/app-module` alongside
		// `code:module:d:src/app-module`, with the edge pointing at the twin.
		allScanned, _ = g.store.ListStandingExtractionsByRole(domainKey, opts.ExtractionRole)
	} else {
		allScanned, _ = g.store.ListScanExtractions(revisionID, domainKey)
	}
	// The index answers "what type is the node of this file" for a reference
	// from another file (or from the file to itself), and Phase 2 answers it
	// for the file's own facts. Both ask fileNodeType, so both give one key.
	g.scanFileIndex = g.buildScanFileIndex(allScanned)
	defer func() { g.scanFileIndex = scanFileIndex{} }()
	if opts.ExtractionRole == "" || opts.ExtractionRole == store.StructuralExtractionRole {
		// The repair probes the checkout for every file node, so it runs only
		// where the whole domain is judged (see ResolveOptions.RepairFileNodes),
		// not on each resolve of a model scan or a refresh.
		if opts.RepairFileNodes {
			if err := g.repairFileNodes(domainKey, revisionID); err != nil {
				return nil, fmt.Errorf("%s: repair source file identities: %w", CodeFileNodeFold, err)
			}
		}
		if err := g.loadFoldedFileKeys(); err != nil {
			return nil, fmt.Errorf("%s: load folded file keys: %w", CodeFileNodeRedirect, err)
		}
	}
	g.scannedPaths = g.scannedPaths[:0]
	for _, row := range allScanned {
		g.scannedPaths = append(g.scannedPaths, row.FilePath)
	}
	g.webEntry, g.webEntryDomain, g.webEntryServices = nil, "", nil
	defer func() { g.scannedPaths, g.webEntry, g.webEntryDomain, g.webEntryServices = nil, nil, "", nil }()
	g.restateFileNodes(domainKey, revisionID)

	// Snapshot the domain's own hosts (manifest infra + declared services)
	// once, before any http_call fact is classified — see isExternalHost.
	g.domainOwnHosts = g.ownHostsForDomain(domainKey)
	defer func() { g.domainOwnHosts = nil }()
	g.domainConfig = g.configHosts[domainKey]
	g.currentDomain = domainKey
	g.srcCache = map[string]string{}
	g.skippedNoted = false
	g.cappedNoted = nil
	g.siteCache, g.siteDone, g.derived, g.coveredSet, g.baseServed, g.gqlIdx = nil, false, nil, nil, nil, nil
	g.resolveRole = opts.ExtractionRole
	defer func() {
		g.resolveRole = ""
		g.domainConfig = nil
		g.srcCache = nil
		g.liveCache = nil
		g.codeCache, g.codeCacheOrder, g.codeCacheBytes = nil, nil, 0
		g.mountFB, g.mountFBOrder, g.mountFBBytes = nil, nil, 0
		g.valRes = nil
		g.stmt, g.stmtFor = nil, nil
		g.currentDomain = ""
		g.siteCache, g.siteDone, g.derived, g.coveredSet, g.baseServed, g.gqlIdx = nil, false, nil, nil, nil, nil
	}()
	g.applyMountFacts(allFiles, domainKey)
	g.precisionEndpoints(allFiles)
	allFiles = g.injectConfigUses(allFiles, domainKey)
	if err := g.withdrawStaleClientOpUses(domainKey, revisionID, allFiles); err != nil {
		return nil, err
	}

	// Snapshot the packages this domain publishes itself (existing service
	// nodes + every declares_service fact in this batch) before any
	// dependency fact resolves its target — see ownPackagesForDomain.
	g.domainOwnPackages = g.ownPackagesForDomain(domainKey, allFiles)
	defer func() { g.domainOwnPackages = nil }()

	// Phase 2: Create nodes and edges from facts
	type pendingParentFact struct {
		filePath string
		fact     Fact
	}
	var parentRetries []pendingParentFact
	for _, ff := range allFiles {
		// The type of the file's node, by the one rule every reference to the
		// file follows too (file_node.go): what the model's reading of the
		// current content states, else what the structural reading derives,
		// else the type the node already has, else the default for a reading
		// with facts. Every fact of the file goes by the one key it gives.
		fileNodeType := g.decideOwnFileKey(domainKey, ff.filePath, g.fileNodeType(ff.fromType, ff.facts))
		// Build the per-file import map: symbol → resolved file path (no ext).
		// This allows provides/parent resolution to consult this file's imports first,
		// making CONTAINS edges deterministic and immune to same-class-name collisions.
		g.currentFileImportMap = buildFileImportMap(ff.filePath, ff.facts)
		g.currentFilePkgImports = buildFilePackageImports(ff.facts)
		g.currentFileImportSpecs = fileImportSpecifiers(ff.facts)
		g.currentFilePath = ff.filePath
		g.detSetFile(ff.filePath, ff.extractionID)
		// The file's node stands under another type than the one just decided
		// (its decorator changed, or a model now states what it is) and the
		// reading may hold no fact that asks for the node: it moves here.
		if fileNodeType != "" {
			if n := g.codeNodeOfFile(domainKey, ff.filePath); n != nil && n.FilePath != "" {
				if key := g.ownFileKey(domainKey, ff.filePath, fileNodeType); isCodeKey(key) && n.NodeKey != key {
					g.ensureNodeID(domainKey, revisionID, key, inferNameFromPath(ff.filePath), ff.filePath)
				}
			}
		}
		// Definitions before references within a file: a model_relation processed
		// before its enum/model definition materializes a phantom node.
		sort.SliceStable(ff.facts, func(i, j int) bool {
			return factKindOrder(ff.facts[i].Kind) < factKindOrder(ff.facts[j].Kind)
		})
		for _, fact := range ff.facts {
			if fact.FromType == "" {
				fact.FromType = fileNodeType
			} else {
				fact.FromType, _ = NormalizeNodeType(g.reg, "code", fact.FromType)
			}
			created, unresolved, err := g.resolveOneFact(domainKey, revisionID, ff.filePath, fact, knownEntities, opts.IncludeDevDeps)
			if err != nil {
				return nil, fmt.Errorf("resolving %s fact in %s: %w", fact.Kind, ff.filePath, err)
			}
			result.NodesCreated += created.nodes
			result.EdgesCreated += created.edges
			result.EvidenceCreated += created.evidence
			result.UnsupportedEndpoints += created.unsupportedEndpoints
			result.addUnresolvedRequires(created.unresolvedRequires)
			if unresolved != nil {
				if fact.Kind == "parent" {
					// Parent node may simply not exist yet (created by a file
					// processed later) — retry after all files are resolved.
					parentRetries = append(parentRetries, pendingParentFact{filePath: ff.filePath, fact: fact})
				} else {
					result.Unresolved = append(result.Unresolved, *unresolved)
				}
			}
		}
		g.currentFileImportMap = nil
		g.currentFilePkgImports = nil
		g.currentFileImportSpecs = nil
		g.currentFilePath = ""
	}

	// Second pass: parent facts that failed on file ordering.
	for _, pf := range parentRetries {
		g.detSetFile(pf.filePath, 0)
		g.currentFilePath = pf.filePath
		created, unresolved, err := g.resolveOneFact(domainKey, revisionID, pf.filePath, pf.fact, knownEntities, opts.IncludeDevDeps)
		if err != nil {
			return nil, fmt.Errorf("resolving %s fact in %s: %w", pf.fact.Kind, pf.filePath, err)
		}
		result.NodesCreated += created.nodes
		result.EdgesCreated += created.edges
		result.EvidenceCreated += created.evidence
		result.addUnresolvedRequires(created.unresolvedRequires)
		if unresolved != nil {
			result.Unresolved = append(result.Unresolved, *unresolved)
		}
	}
	g.currentFilePath = ""

	// Third pass (deterministic only): the name-resolved facts held back
	// until every structural node in the batch exists.
	if g.detOn() {
		g.det.secondPass = true
		// The structural base is complete now — index every name in it once.
		g.detResetNameIndex()
		for _, df := range g.det.deferred {
			g.detSetFile(df.filePath, 0)
			// injects/provides resolve the specifier first, so the file's own
			// import declarations have to come back with the fact.
			g.currentFileImportMap = df.importMap
			g.currentFilePath = df.filePath
			created, unresolved, err := g.resolveOneFact(domainKey, revisionID, df.filePath, df.fact, knownEntities, opts.IncludeDevDeps)
			if err != nil {
				return nil, fmt.Errorf("resolving %s fact in %s: %w", df.fact.Kind, df.filePath, err)
			}
			result.NodesCreated += created.nodes
			result.EdgesCreated += created.edges
			result.EvidenceCreated += created.evidence
			result.addUnresolvedRequires(created.unresolvedRequires)
			if unresolved != nil {
				result.Unresolved = append(result.Unresolved, *unresolved)
			}
		}
		g.currentFileImportMap = nil
		g.currentFilePath = ""
	}

	// Everything past this point is derived from the graph, not read out of a
	// file — nothing more is attributed to an extraction.
	g.detSetFile("", 0)

	// A fact the verifier rejected at creation leaves its edge inactive, but
	// the node it named was minted by the ensure-node path with a row of its
	// own. Retire those before the passes below read the node set: an
	// external_system that is gone cannot be materialized into an endpoint.
	// A call whose path no endpoint stated so far: every fact of the batch is
	// resolved now, and every drop of the precision pass is behind us.
	if err := g.linkPendingCalls(domainKey, revisionID, result); err != nil {
		return nil, err
	}
	if err := g.reconcileFactNodes(domainKey, revisionID); err != nil {
		return nil, err
	}
	if err := g.retireOrphanReferencedEntities(domainKey, revisionID); err != nil {
		return nil, err
	}
	if err := g.applyBindings(domainKey, revisionID, result); err != nil {
		return nil, err
	}
	g.joinPatternConsumers(domainKey, revisionID)

	// Post-resolve: detect module nodes from graph structure and fix edge types.
	// A module = node with ≥2 outbound import edges, 0 endpoints, 0 service actions.
	// This is generic (not framework-specific) — modules wire things, they don't DO things.
	//
	// fixModuleEdges and materializeExternalEndpoints follow the files that
	// were just read: a module is recognised from the edges this batch created,
	// and a boundary endpoint from an http_call in it. They stay on every path.
	g.fixModuleEdges(domainKey)
	var hygiene GraphHygieneStats
	if opts.derivedPassesOn() {
		// MERGE BEFORE MATERIALIZE, and the order is the contract between the
		// two. mergeExternalSystemsIntoServices repoints the external_system
		// placeholder an http_call minted for a host that turned out to be
		// this domain's own service, and deletes it; materializeExternalEndpoints
		// then reads those placeholders' status to decide what is still
		// external. Materialising first publishes an `external` endpoint node
		// and a CALLS_ENDPOINT edge for a call inside the domain, whose
		// endpoint already exists locally.
		//
		// Deterministic mode queues no pending endpoint at all (minting a
		// contract from a client's guess is what it exists to refuse), so the
		// structural path runs materialize without the merge and materializes
		// nothing.
		g.mergeExternalSystemsIntoServices(domainKey)
	}
	if err := g.materializeExternalEndpoints(domainKey, revisionID); err != nil {
		return nil, err
	}
	g.foldBraceEndpoints(domainKey, revisionID)
	g.reconcileEndpointLocality(domainKey)
	if opts.derivedPassesOn() {
		// Everything below re-derives the whole domain from the whole graph.
		// Correct after a scan, and the dominant cost of a per-commit refresh.
		if err := g.deriveServiceContains(domainKey, revisionID); err != nil {
			return nil, err
		}
		g.detectContainsConflicts(domainKey, revisionID)
		g.detectContainsCycles(domainKey, revisionID)
		hygiene = g.applyGraphHygiene(domainKey)
		result.Hygiene = hygiene
		// Deterministic flow derivation: always fresh after each resolve.
		// This replaces the LLM phase-2 flow tracing (which is gated off).
		// Flows are derived from endpoint → controller → transitive INJECTS closure.
		if err := g.DeriveFlows(domainKey, revisionID); err != nil {
			return nil, fmt.Errorf("ResolveExtractions derive flows: %w", err)
		}
	}
	// Evidence writes journal events; a failure swallowed on a void path
	// (ensureNodeID) must abort the transaction, not commit a journal hole.
	if g.evidenceErr != nil {
		return nil, fmt.Errorf("ResolveExtractions evidence: %w", g.evidenceErr)
	}
	// Mark resolved exactly what this resolve resolved — its own role's rows
	// when it owns only one.
	if err := g.store.MarkExtractionsResolvedByRole(revisionID, domainKey, opts.ExtractionRole); err != nil {
		return nil, fmt.Errorf("ResolveExtractions mark resolved: %w", err)
	}
	if err := g.store.MarkExtractionIDsResolved(adoptedIDs); err != nil {
		return nil, fmt.Errorf("ResolveExtractions mark adopted resolved: %w", err)
	}
	if opts.ExtractionRole == "" {
		adoptedFiles := map[string]bool{}
		for _, r := range rawExtractions {
			adoptedFiles[r.FilePath] = true
		}
		if err := g.store.CloseSupersededExtractions(revisionID, domainKey, wantBlob, adoptedFiles); err != nil {
			return nil, fmt.Errorf("ResolveExtractions close superseded: %w", err)
		}
	}
	if opts.ExtractionRole != "" {
		result.ExtractionsResolved = len(extractions)
	} else if n, err := g.CountResolvedExtractions(revisionID, domainKey); err == nil {
		result.ExtractionsResolved = n
	}
	if err := g.detFlush(result); err != nil {
		return nil, fmt.Errorf("ResolveExtractions: %w", err)
	}
	g.retireStemImports(stemDisplaced, stemImporters, revisionID)
	if opts.derivedPassesOn() {
		// The quality report reads the whole domain to judge a whole scan;
		// one commit's worth of files is not a scan to judge.
		result.QualityWarnings = g.BuildScanQualityReport(domainKey)
	}

	g.emitter.Emit(ScanEvent{
		Kind:  EventResolveComplete,
		Phase: "resolve",
		Data: map[string]any{
			"nodes_created":               result.NodesCreated,
			"edges_created":               result.EdgesCreated,
			"evidence_created":            result.EvidenceCreated,
			"files_processed":             result.FilesProcessed,
			"topic_endpoints_suppressed":  hygiene.TopicEndpointsSuppressed,
			"controller_contains_removed": hygiene.ControllerContainsRemoved,
			"service_duplicates_merged":   hygiene.ServiceDuplicatesMerged,
		},
	})

	return result, nil
}

type createdCounts struct {
	unsupportedEndpoints int
	nodes                int
	edges                int
	evidence             int
	// unresolvedRequires: names a traced flow's requires list gave that match
	// no node of the domain. No node is minted for them; they are reported.
	unresolvedRequires []UnresolvedRef
}

type fileFacts struct {
	// extractionID is the scan_extractions row these facts came from —
	// deterministic mode writes what it refused to resolve back onto it.
	extractionID int64
	filePath     string
	fromType     string // file-level from_type from API (not from individual facts)
	facts        []Fact
}

func (g *Graph) collectKnownEntities(allFiles []fileFacts) map[string]bool {
	// This is a simplified version — collects all "to" targets and "from" sources
	// In reality would also query existing graph nodes
	entities := make(map[string]bool)

	// Get existing nodes from graph
	nodes, _ := g.store.ListNodes(store.NodeFilter{})
	for _, n := range nodes {
		entities[n.Name] = true
		entities[n.NodeKey] = true
	}

	// Collect from extraction facts
	for _, ff := range allFiles {
		for _, f := range ff.facts {
			if f.From != "" {
				entities[f.From] = true
			}
			if f.To != "" {
				entities[f.To] = true
			}
		}
	}
	return entities
}

// extractionModel reads the model name a scan_extractions row's metadata carries.
func extractionModel(metadata string) string {
	if metadata == "" || metadata == "{}" {
		return ""
	}
	var m struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal([]byte(metadata), &m)
	return m.Model
}

// stampModel adds the model that asserted the open file's facts to the
// metadata of a model-extractor evidence row. Other extractors (parser,
// structural, derived passes) never carry one.
func (g *Graph) stampModel(extractorID, metadata string) string {
	if g.currentModel == "" || extractorID != "chronicle-scan" {
		return metadata
	}
	m := map[string]any{}
	if metadata != "" {
		_ = json.Unmarshal([]byte(metadata), &m)
	}
	if _, ok := m["model"]; ok {
		return metadata
	}
	m["model"] = g.currentModel
	buf, err := json.Marshal(m)
	if err != nil {
		return metadata
	}
	return string(buf)
}

func (g *Graph) resolveOneFact(domainKey string, revisionID int64, filePath string, fact Fact, known map[string]bool, includeDevDeps bool) (createdCounts, *UnresolvedRef, error) {
	prev := g.rc
	rc := &resolveCtx{file: filePath, fact: fact}
	g.rc = rc
	counts, unresolved, err := g.resolveOneFactInner(domainKey, revisionID, filePath, fact, known, includeDevDeps)
	g.rc = prev
	if err == nil {
		g.noteResolved(rc, counts, unresolved)
	}
	return counts, unresolved, err
}

func (g *Graph) resolveOneFactInner(domainKey string, revisionID int64, filePath string, fact Fact, known map[string]bool, includeDevDeps bool) (createdCounts, *UnresolvedRef, error) {
	var counts createdCounts
	g.currentModel = g.fileModels[filePath]
	// Evidence extractor identity follows the fact's provenance: AST-derived or
	// AST-corroborated facts emit "chronicle-ast", pure-LLM facts "chronicle-scan".
	extractorID := factExtractorID(fact)

	// Deterministic mode resolves names only against a complete structural
	// base — see detDefer.
	if g.detDefer(filePath, fact) {
		g.rc.deferred = true // the second pass resolves it and says what became of it
		return g.skip(counts, "")
	}

	switch fact.Kind {
	case "mount":
		// A mount fact is verified and applied by the route pre-pass; the
		// pre-pass wrote its one ledger row, so this writes neither a node
		// nor a row.
		g.rc.noted = true
		return counts, nil, nil
	case "import":
		// Filter: skip infrastructure and architectural deps
		if !ShouldTrackDependency(fact.To) {
			return g.skipCode(counts, CodeImportUntracked, "infrastructure or architectural dependency")
		}
		// An asset is a real dependency and not a module: a stylesheet or an
		// icon has no behaviour to ask about, and a code:provider node for it
		// is a leaf that only makes the graph bigger. Nothing is recorded —
		// it is not an unresolved NAME either, and the unresolved list is the
		// rescan queue's input.
		if g.detOn() && structural.IsNonCodeImport(fact.To) {
			return g.skipCode(counts, CodeImportNonCode, "an asset, not a module")
		}

		// Create evidence for an import relationship
		assertion := buildImportAssertion(fact)
		assertionJSON, _ := json.Marshal(assertion)

		// Try to find or create the edge — use fact-provided types
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		toName := inferNameFromImport(fact.To)

		// Ensure from-node exists
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		// R8-import: for relative import specifiers ("./x" or "../x") resolve the
		// target path deterministically from the importing file's directory.
		// This is immune to same-class-name collisions across services (e.g. four
		// prisma.service.ts files in one domain) because we never touch the alias
		// table — we go straight to the path-keyed node.
		// Non-relative (bare) imports fall through to the alias / stem path below.
		var toNodeKey string
		var toID int64
		directory := fact.To == "." || fact.To == ".." || fact.To == "./" || fact.To == "../"
		if directory || strings.HasPrefix(fact.To, "./") || strings.HasPrefix(fact.To, "../") {
			resolvedPath := filepath.Join(filepath.Dir(filePath), fact.To)
			// Dot specifiers name directories, never provider names. Only
			// resolve an index that the graph has actually seen.
			if directory {
				if importEcosystemOfFile(filePath) != "npm" || !filepath.IsLocal(resolvedPath) {
					return g.skipCode(counts, CodeUnresolved, "unsupported directory import")
				}
				resolvedPath = filepath.Join(resolvedPath, "index")
			}
			resolvedPath = strings.ReplaceAll(resolvedPath, "\\", "/")
			// Which real file is behind the specifier. An import names a module,
			// not a file: "./x.service" is x.service.ts, .tsx, .js or .jsx, and
			// only the index knows which of them the graph has actually read.
			// A file this resolve did not read is still a file the graph may
			// know: by a stored reading, or by the node that stands for it.
			keyPath, targetFile := g.importReferencePath(domainKey, resolvedPath)
			if directory && targetFile == "" {
				return g.skipCode(counts, CodeUnresolved, "directory import has no known index")
			}

			// The node of that file, whatever its type (file_node.go). The
			// class name suggests a type only when nothing states one and the
			// file has no node.
			suggested := ""
			if len(fact.Symbols) > 0 {
				suggested = inferNodeTypeFromClassName(fact.Symbols[0])
			}
			toNodeKey = g.fileKey(domainKey, keyPath, suggested)

			// The KEY drops the extension by convention; the node's file_path
			// must not. resolvedPath was passed as both, so an import target
			// got file_path "src/x.service" — a path no file has and no diff
			// ever names, which put its evidence outside every file-scoped
			// supersede and left the node active after its file was gone.
			//
			// Empty when the graph has not read the target yet: that is the
			// honest answer for a placeholder, and ensureNodeID fills the real
			// path in when the file is finally scanned.
			toID = g.ensureNodeID(domainKey, revisionID, toNodeKey, inferNameFromPath(resolvedPath), targetFile)
		} else {
			// Bare (non-relative) import — use existing alias / stem resolution.
			// Check if target already exists as a different type (e.g. controller)
			// to avoid creating duplicate provider nodes for controllers.
			toNodeKey = typedNodeKeyFromImport(domainKey, fact.To, fact.ToType)
			if fact.ToType == "" || fact.ToType == "provider" {
				ctrlKey := canonicalNodeKey("code:controller:" + domainKey + ":" + toName)
				if _, err := g.store.GetNodeIDByKey(ctrlKey); err == nil {
					toNodeKey = ctrlKey
				}
				dotCase := normalizePascalCase(toName)
				altKey := canonicalNodeKey("code:provider:" + domainKey + ":" + dotCase)
				if _, err := g.store.GetNodeIDByKey(altKey); err == nil {
					toNodeKey = altKey
				}
			}
			// SQ-Contract 1: a bare import of a package no in-repo node
			// claims lands on the SAME code:package node the manifest pass
			// mints, so a package that is declared AND imported is one node.
			// Only for provider-shaped targets from a file whose ecosystem
			// the extension names; C# usings and Go import paths do not map
			// to package names and keep the code:provider path.
			var pkgKey, pkgName, pkgAsWritten string
			legacyKey := toNodeKey
			if fact.ToType == "" || fact.ToType == "provider" {
				if eco := importEcosystemOfFile(filePath); eco != "" {
					pkg, _ := ParsePackageSpecifier(fact.To)
					if eco == "python" {
						// "a.b.c" names the distribution root "a".
						pkg, _, _ = strings.Cut(pkg, ".")
					}
					if pkg != "" && toNodeKey == typedNodeKeyFromImport(domainKey, fact.To, fact.ToType) {
						pkgAsWritten = pkg
						pkgName = pkg // as written: the manifest path stores fact.To the same way
						pkgKey = packageNodeKey(domainKey, eco, deps.Normalize(eco, pkg))
					}
				}
			}
			candidates, err := g.store.FindCodeNodesByAlias(domainKey, toName, "")
			// A graph built before packages had their own node holds
			// code:provider:<d>:<package> for a package-shaped import. That
			// node is not an in-repo claim; it is the twin this routing
			// retires, so it must not win the alias lookup. It loses its
			// evidence as each importing file is rescanned.
			if pkgKey != "" && len(candidates) == 1 && toName == pkgAsWritten &&
				candidates[0].NodeKey == legacyKey && candidates[0].NodeType == "provider" &&
				candidates[0].FilePath == "" && candidates[0].Name == pkgAsWritten {
				candidates = nil
			}
			if err == nil && len(candidates) == 1 {
				toID = candidates[0].NodeID
				toNodeKey = candidates[0].NodeKey
			} else {
				if pkgKey != "" {
					toNodeKey = pkgKey
					// A package this domain publishes itself is its service
					// node, not a second code:package: the manifest branch
					// resolves it through the same snapshot (a sibling's
					// declares_service may not have run yet, which is why
					// the snapshot and not the store is asked).
					if svcKey, ok := g.domainOwnPackages[flattenName(pkgAsWritten)]; ok {
						toNodeKey = svcKey
					}
				} else {
					pkgName = toName
				}
				toID = g.ensureNodeID(domainKey, revisionID, toNodeKey, pkgName, "")
			}
		}

		// Guard: never create a self-edge via the import handler.
		if fromID != 0 && toID != 0 && fromID == toID {
			return g.skip(counts, "")
		}

		// Determine edge type based on from/to node types
		edgeType := inferImportEdgeType(fromNodeKey, toNodeKey)
		edgeKey := fromNodeKey + "->" + toNodeKey + ":" + edgeType
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey:             edgeKey,
			FromNodeID:          fromID,
			ToNodeID:            toID,
			FromNodeKey:         fromNodeKey,
			ToNodeKey:           toNodeKey,
			EdgeType:            edgeType,
			DerivationKind:      "hard",
			Active:              true,
			LastSeenRevisionID:  revisionID,
			Confidence:          0.9,
			Freshness:           1.0,
			TrustScore:          0.9,
			Metadata:            "{}",
			ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err != nil {
			// Edge might already exist — that's fine
			return g.skip(counts, "")
		}
		counts.edges++

		// Add evidence with assertion
		confidence := fact.Confidence
		if confidence == 0 {
			confidence = 0.95
		}
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind:       "edge",
			SourceKind:       "file",
			FilePath:         filePath,
			ExtractorID:      extractorID,
			ExtractorVersion: "1.0",
			Confidence:       confidence,
			RevisionID:       revisionID,
			AssertionKind:    "import_specifier",
			Assertion:        string(assertionJSON),
		})
		counts.evidence++

	case "dependency":
		// Section policy (SQ-Contract 2 axis 1): dependencies/optionalDependencies
		// → "manifest"; peerDependencies → "manifest_peer"; devDependencies →
		// skipped entirely unless the domain's scan config opted in. Default the
		// section on the fact itself so buildDependencyAssertion's evidence
		// records the SAME section this routing decision was made on.
		if fact.Section == "" {
			fact.Section = "dependencies"
		}
		// "indirect" is a Go transitive requirement: dev-like, opt-in.
		if (IsDevDepSection(fact.Section) || fact.Section == "indirect") && !includeDevDeps {
			return g.skipCode(counts, CodeDepDevSection, "a dev-like dependency section (devDependencies, indirect) with include_dev_deps off")
		}

		// Filter: skip infrastructure and architectural deps
		fromDeps := fact.Origin == depsOrigin
		if fromDeps {
			// An internal (project/workspace) reference is the repository's
			// own structure and is never dropped as noise.
			// Only infrastructure is noise to the manifest pass: frameworks
			// and drivers (@nestjs/*, kafkajs, Confluent.Kafka) are facts.
			if fact.Section != "project" && ClassifyDependencyIn(fact.Ecosystem, fact.To) == DepInfrastructure {
				return g.skipCode(counts, CodeDepInfrastructure, "a dependency the manifest pass classifies as infrastructure noise")
			}
		} else if !ShouldTrackDependency(fact.To) {
			return g.skip(counts, "")
		}
		depConfidence := 0.95
		if fromDeps {
			depConfidence = 1.0
		}

		dependencySource := "manifest"
		if fact.Section == "peerDependencies" {
			dependencySource = "manifest_peer"
		}

		// Pick assertion kind based on file type
		assertionKind, assertion := buildDependencyAssertion(filePath, fact)
		if fromDeps {
			assertionKind, assertion = buildManifestLineAssertion(fact)
		}

		// Workspace-aware from-node: a manifest dependency edge originates at
		// the OWNING package's service node — the declares_service node minted
		// from this SAME package.json file — not a generic per-file code node.
		// A monorepo's packages/foo/package.json "dependencies" describe what
		// @okeep/foo depends on, not what the manifest file itself depends on.
		// Look up the service node FIRST and only mint the file's code:module
		// node as a fallback on a miss — minting it unconditionally (the
		// previous ordering) left a permanent edge-less orphan node behind on
		// every manifest fact whose service node WAS found, since fromNodeKey
		// gets overwritten below and nothing ever points at the discarded node.
		var fromNodeKey string
		var fromID int64
		fromService := false
		if svc, err := g.store.GetServiceNodeByFilePath(domainKey, filePath); err == nil && svc != nil {
			fromNodeKey = svc.NodeKey
			fromID = svc.NodeID
			fromService = true
		} else {
			fromNodeKey = g.ownFileKey(domainKey, filePath, fact.FromType)
			fromID = g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		}

		// To-node, sibling-first: in a monorepo the dependency target is often
		// a package THIS domain publishes (shared's @okeep/ui depends on
		// shared's @okeep/tokens). Resolving blind minted a
		// code:provider:<domain>:@okeep/tokens stub right next to the real
		// service:service:<domain>:@okeep/tokens node the sibling's
		// declares_service fact created — a twin, with the DEPENDS_ON edge
		// landing on the stub, so no edge ever connected the two sibling
		// packages. Mirrors the declares_service / calls_service lookup
		// order: existing service node first, mint only on a miss.
		//
		// The lookup is against domainOwnPackages, not the store, because
		// the sibling's declares_service fact may not have been resolved
		// yet (file order is not guaranteed) — that snapshot already
		// includes this batch's declarations. ensureNodeID creates the
		// service node when it is the first to arrive; the sibling's own
		// declares_service fact then updates it in place (same key, same
		// layer/type) and attaches its file path and aliases.
		var toNodeKey string
		if svcKey, ok := g.domainOwnPackages[flattenName(depsOwnLookupName(fact))]; ok {
			toNodeKey = svcKey
		} else if fromDeps && fact.Section != "project" {
			// The deterministic pass names the package exactly (a Go module
			// path, a NuGet id, a Maven coordinate); the npm-shaped import
			// parser would reduce "github.com/x/y" to its host.
			toNodeKey = packageNodeKey(domainKey, fact.Ecosystem, fact.To)
		} else if eco := deps.EcosystemOfManifest(filePath); !fromDeps && eco != "" && fact.Section != "project" {
			// A model-origin dependency read from a manifest names the same
			// package the deterministic pass mints (code:package:<eco>:<name>).
			// Routing it there keeps ONE node and one DEPENDS_ON per package
			// on the MCP path, which has no sanitizer, whichever pass lands
			// first.
			toNodeKey = packageNodeKey(domainKey, eco, deps.Normalize(eco, fact.To))
		} else {
			// Not ours: the SAME package node shape code imports produce
			// (SQ-Contract 1) — one node per package whether it's reached
			// via a source import or a manifest dependency entry.
			toNodeKey = typedNodeKeyFromImport(domainKey, fact.To, fact.ToType)
		}
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, fact.To, "")

		edgeKey := fromNodeKey + "->" + toNodeKey + ":DEPENDS_ON"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			FromNodeID: fromID, ToNodeID: toID,
			EdgeType: "DEPENDS_ON", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: depConfidence, Freshness: 1.0, TrustScore: depConfidence,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
			DependencySource: dependencySource,
		})
		if err == nil {
			counts.edges++
			// A model fact that resolved BEFORE the manifest's service node
			// existed started at the manifest's file node. Now that the
			// service owns the manifest, that earlier edge is the same
			// claim from the wrong origin: retire it so the package has one
			// manifest DEPENDS_ON, from the service.
			if fromService {
				g.retireFileNodeManifestEdges(filePath, fromID, toID)
			}
		}

		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: depConfidence, RevisionID: revisionID,
			AssertionKind: assertionKind, Assertion: assertion,
		})
		counts.evidence++

	case "publishes_package":
		counts = g.resolvePublishesPackage(domainKey, revisionID, filePath, fact, extractorID)

	case "http_call":
		// External HTTP call — create service edge + evidence
		// First, try to resolve hostname against known service aliases
		//
		// A call site is code in a source file that runs. A test, a fixture, a
		// mock, an .env / .example file or a config file holds addresses (the
		// config evidence row), never a call.
		if fact.Origin != configUseOrigin && isNonCallSiteFile(filePath) {
			return g.skipCode(counts, CodeCallNotCallSite, "a test, fixture, mock or config file is no call site")
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)

		// A method glued in front of the address ("GET https://…") is the
		// fact's method, not part of the address.
		if bare := stripCallMethod(fact.Target); bare != strings.TrimSpace(fact.Target) {
			if fact.Method == "" {
				fact.Method = strings.ToUpper(strings.Fields(fact.Target)[0])
			}
			fact.Target = bare
		}
		if fact.site != nil && fact.site.recordBase {
			// The base is a field of a record the client is given (`partner.hookUrl`): its
			// name says what the address is for, not which service answers to it.
			if ub, ok := g.unboundCallOf(fact); ok {
				return g.keepUnboundCall(counts, domainKey, revisionID, filePath, fact, ub, fromNodeKey, fromID, extractorID)
			}
		}
		statedTarget := fact.Target
		// What the claim's target says, then, when that names no peer and the claim is matched to a
		// request sink, what the sink says: the code's own reading of the address.
		evalTarget := func(f Fact) (httpTarget, Fact, *UnresolvedRef) {
			t := g.classifyHTTPTarget(filePath, f)
			if t.unresolved != nil {
				return t, f, t.unresolved
			}
			// A config default that is a loopback or development host names no
			// service: the callee is named after the config key.
			t = nameLoopbackDefault(t)
			f.Target = t.target
			if !t.pathOnly {
				// What is left must name a network peer: a function name, a member
				// access or a file name the model put in the target is no host.
				peerKind, peerTarget := peerHTTPCall, f.Target
				if t.hostPattern != "" {
					peerKind, peerTarget = peerComputedHost, t.hostPattern
				}
				if ok, why := networkPeer(peerKind, peerTarget, g.peerKnowledge(domainKey, filePath)); !ok {
					return t, f, g.unresolvedCall(filePath, strings.TrimSpace(f.Target), why, CodeCallNotPeer)
				}
			}
			return t, f, nil
		}
		detMark := g.detUnresolvedMark(filePath)
		tgt, fact2, unres := evalTarget(fact)
		if unres != nil && fact.site != nil && fact.Origin != callSiteOrigin {
			if st := fact.site.Target(); st != "" && st != strings.TrimSpace(fact.Target) && fact.site.URL.Bound() {
				re := fact
				re.Target = st
				if t2, f2, u2 := evalTarget(re); u2 == nil {
					g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeValResolved, strings.TrimSpace(fact.Target)+" -> "+st+" (the request sink's address)")
					tgt, fact2, unres = t2, f2, nil
				}
			}
		}
		if unres != nil && (unres.Code == CodeCallConfigUnresolved || unres.Code == CodeCallNotPeer) {
			// The base address is a name nothing in the repository gives a value
			// and the call writes a path: the call is kept as a reference, the
			// name in the record (W13). Nothing is named after the variable.
			if ub, ok := g.unboundCallOf(fact); ok {
				g.detUnresolvedRollback(filePath, detMark)
				return g.keepUnboundCall(counts, domainKey, revisionID, filePath, fact, ub, fromNodeKey, fromID, extractorID)
			}
		}
		if unres != nil {
			return counts, unres, nil
		}
		fact = fact2
		pathOnly := tgt.pathOnly

		targetName := inferExternalSystemName(fact.Target)
		if hostIsName(fact.Target) && !g.peerNameResolves(domainKey, callAddressOf(fact.Target).host) {
			// a name in host position names the callee by its words, not by the
			// variable's spelling
			if c := calleeNameFromConfigKey(lastMemberOf(callAddressOf(fact.Target).host)); c != "" {
				targetName = c
			}
		}
		// gRPC targets ("grpc://host/pkg.Service/Method") are endpoints too —
		// the method is the transport, not an HTTP verb.
		callMethod := fact.Method
		if sch := callAddressOf(fact.Target).scheme; sch == "grpc" || sch == "grpcs" {
			callMethod = "GRPC"
		}
		// Host-aware classification (Task 5): a genuine third-party host
		// (dotted FQDN matching nothing in the domain's own network) never
		// gets to pretend it's a domain-internal contract — it stays an
		// external_system boundary with no endpoint materialization. See
		// isExternalHost for the full rule.
		external := isExternalHost(g.domainOwnHosts, fact.Target)

		// Evidence: text_contains assertion for the call. Assert the URL *path*,
		// not the resolved URL — source builds URLs from env vars / template
		// literals (`${JERRY_API_URL}/jerry/status`), so the full URL never
		// appears literally and would be rejected at creation-time verification.
		// The full URL is kept in "url" (read by FindUnmatchedHTTPCalls) and
		// method is kept so the external-endpoint post-pass can rebuild the
		// endpoint key.
		assertSubstring := fact.Target
		if p := extractPathFromURL(fact.Target); p != "" {
			assertSubstring = p
		}
		if a := callAddressOf(fact.Target); a.env != "" && a.pathLit != "" && strings.HasPrefix(a.path, a.pathLit) {
			assertSubstring = extractPathFromURL(a.pathLit) // the part of the path the source spells out
			if assertSubstring == "" {
				assertSubstring = a.pathLit
			}
		}
		assertCtx := "fetch"
		if tgt.cfg != nil && tgt.codeText != "" {
			// The host came from a config file: the calling line holds the
			// variable / key / path, never the host. Check that text, on any
			// kind of line; the config file row below checks the host.
			assertSubstring, assertCtx = tgt.codeText, ""
		}
		if fact.Origin == configUseOrigin && fact.EvidenceText != "" {
			// A route annotation of a declarative client: the annotation text
			// on the cited line is the call.
			assertSubstring, assertCtx = fact.EvidenceText, ""
		} else if fact.Origin == configUseOrigin && fact.Text != "" && tgt.cfg == nil {
			// A route table names its upstream in pieces (Envoy `address: orders`
			// and `port_value: 8080`, a Traefik container): the file holds the
			// text the scan cited, not the assembled URL.
			if has, readable := g.sourceHas(filePath, assertSubstring); readable && !has {
				if txt, _ := g.sourceHas(filePath, fact.Text); txt {
					assertSubstring, assertCtx = fact.Text, ""
				}
			}
		}
		// The text the caller file holds for this call, and the line it stands
		// on: the request sink the claim was matched to (calls.go).
		callLine := fact.Line
		if fact.Origin != configUseOrigin {
			assertSubstring, assertCtx, callLine = g.siteAnchor(filePath, fact, callMethod, extractPathFromURL(fact.Target), assertSubstring, assertCtx)
		}
		callRec := g.buildCallAddr(callAddrIn{
			file: filePath, line: callLine, method: callMethod,
			stated: statedTarget, target: fact.Target, tgt: tgt,
		})
		// The base path of the configured address is what a binding's value says:
		// it finds the endpoint of an own service and stays on the arrow's
		// metadata, but the record and the key of the reference hold the path the
		// code writes (refBase: the literal base path of an address written in the
		// code, "" for one read through a name).
		basePrefix := ""
		if tgt.cfg != nil && !tgt.cfg.PathWithheld {
			basePrefix = tgt.cfg.BasePath
		}
		refBase := ""
		if callRec.BasePath != nil {
			refBase = *callRec.BasePath
		}
		addressee := callRec.addressee()
		writtenAddressee := addressee // who the code addresses, before an own host takes the name away
		if callRec.Host != "" && (g.hostIsOwn(targetName) || g.hostIsOwn(callRec.Host)) {
			// a host the domain declared as its own: the call is into the domain's
			// own surface, not a reference to somebody else's endpoint, and its
			// key stays the path's (it is the endpoint the domain serves there)
			addressee = ""
		}
		assertionMap := map[string]any{
			"substring": assertSubstring,
			"url":       fact.Target,
			"method":    fact.Method,
			"addr":      callRec.record(),
		}
		if callLine > 0 && fact.Origin != configUseOrigin {
			// one call, one evidence row: two calls of a file to one service
			// are two rows, whatever the text they cite
			assertionMap["line"] = callLine
		}
		if assertCtx != "" {
			assertionMap["context"] = assertCtx
		}
		assertion, _ := json.Marshal(assertionMap)
		var aliasLocal bool // the host is a service node of THIS domain
		if !pathOnly {
			// Check if hostname matches a known service via DNS alias
			var toNodeKey string
			var toID int64
			toStatus := ""
			resolved := false
			if aliases, err := g.store.ListAliasesByNormalized(strings.ToLower(targetName), "dns"); err == nil && len(aliases) > 0 {
				// Deterministic: a host that matches several services is a name
				// with more than one meaning — no edge, and say which ones.
				if g.detOn() && len(aliases) > 1 {
					keys := make([]string, 0, len(aliases))
					for _, a := range aliases {
						if node, err := g.store.GetNodeByID(a.NodeID); err == nil {
							keys = append(keys, node.NodeKey)
						}
					}
					return counts, g.detNoteUnresolved(filePath, "http_call", targetName, keys), nil
				}
				// Found a matching alias — link to existing service node
				if node, err := g.store.GetNodeByID(aliases[0].NodeID); err == nil {
					toNodeKey = node.NodeKey
					toID = node.NodeID
					toStatus = node.Status
					resolved = true
					aliasLocal = node.DomainKey == domainKey
				}
			}
			if !resolved {
				// The host is one of this domain's own services: the call lands
				// on it, as the merge pass would put it. A placeholder minted
				// here would be merged into an edge that may already exist (the
				// file was read before, or it also states calls_service), and
				// the evidence written below would then stay on the placeholder.
				if svc := g.ownServiceByName(domainKey, targetName); svc != nil {
					toNodeKey, toID = svc.NodeKey, svc.NodeID
					resolved, aliasLocal = true, true
				}
			}
			if !resolved {
				// No alias match — create external_system node
				toNodeKey = canonicalNodeKey("service:external_system:" + domainKey + ":" + targetName)
				toID = g.ensureNodeID(domainKey, revisionID, toNodeKey, targetName, "")
				// Remember the endpoint reference: if the host is still external
				// after the merge pass, the post-pass materializes the endpoint
				// as a boundary node so the contract path isn't lost. Only for
				// internal-shaped hosts — a real third party's path (Telegram's
				// "/bot<token>/sendMessage") is not this domain's contract.
				// Deterministic mode never queues one: materializing it mints a
				// contract node out of a client's guess, which is exactly what
				// "no edge without a unique target" forbids. The path is
				// recorded as unresolved below instead.
				// A host written in full under a cluster-internal suffix of the lexicon is the
				// fleet's own network, whatever its dots say: it has its reference too (W13b 1d).
				clusterHost := external && addrname.InternalSuffix(callAddressOf(fact.Target).host) != ""
				if p := extractPathFromURL(fact.Target); p != "" && (!external || clusterHost) && !g.detOn() {
					g.pendingExtEndpoints = append(g.pendingExtEndpoints, pendingExtEndpoint{
						FromNodeKey: fromNodeKey, FromNodeID: fromID,
						ToNodeKey: toNodeKey, Method: callMethod, Path: basePrefix + p, File: filePath,
						Line: callLine, Assertion: string(assertion), ExtractorID: extractorID,
						Addressee: addressee, HostName: targetName, RefPath: refBase + p,
					})
				}
			} else if aliasLocal && toStatus == "external" && !g.detOn() {
				// The host is a placeholder of a service another repository runs (a deployment
				// document lists the fleet's services): the call is a reference to that
				// service's endpoint, like one to a host nothing knows (W13b 1d).
				if p := extractPathFromURL(fact.Target); p != "" {
					g.pendingExtEndpoints = append(g.pendingExtEndpoints, pendingExtEndpoint{
						FromNodeKey: fromNodeKey, FromNodeID: fromID,
						ToNodeKey: toNodeKey, Method: callMethod, Path: basePrefix + p, File: filePath,
						Line: callLine, Assertion: string(assertion), ExtractorID: extractorID,
						Addressee: writtenAddressee, HostName: targetName, RefPath: refBase + p, Placeholder: true,
					})
				}
			}

			// Deterministic: an http call is never construction-fixed. Whether the
			// alias table named the target or an external_system stood in for it,
			// which service that host IS remains a guess — and an alias added
			// later must look like the same claim getting better evidence, not
			// like a downgrade from "hard".
			callDerivation, callConfidence := "linked", 0.85
			if g.detOn() {
				callDerivation, callConfidence = "inferred", detNameMatchConfidence
			}
			edgeKey := fromNodeKey + "->" + toNodeKey + ":CALLS_SERVICE"
			_, err := g.store.UpsertEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
				FromNodeID: fromID,
				ToNodeID:   toID,
				EdgeType:   "CALLS_SERVICE", DerivationKind: callDerivation, Active: true,
				LastSeenRevisionID: revisionID, Confidence: callConfidence, Freshness: 1.0, TrustScore: callConfidence,
				Metadata: callEdgeMeta(tgt), ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
			})
			if err == nil {
				counts.edges++
			}

			_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				LineStart: callLine, LineEnd: callLine,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: callConfidence, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(assertion),
			})
			counts.evidence++
			g.configEvidence(edgeKey, tgt.cfg, fact, fact.Method, callConfidence, revisionID, extractorID)
		}

		// A relative URL in browser code is a call to the origin that serves the
		// page: the repository's web entry point, when there is exactly one.
		// With none or several the call stays what it was (a path matched to an
		// endpoint that has an owner, else unresolved).
		viaEntry := false
		if pathOnly && g.browserCodeFile(filePath) {
			if entry := g.webEntryPoint(domainKey, filePath); entry != nil && fromID != 0 {
				callDerivation, callConfidence := "linked", 0.85
				if g.detOn() {
					callDerivation, callConfidence = "inferred", detNameMatchConfidence
				}
				edgeKey := fromNodeKey + "->" + entry.NodeKey + ":CALLS_SERVICE"
				if _, err := g.store.UpsertEdge(store.EdgeRow{
					EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: entry.NodeKey,
					FromNodeID: fromID, ToNodeID: entry.NodeID,
					EdgeType: "CALLS_SERVICE", DerivationKind: callDerivation, Active: true,
					LastSeenRevisionID: revisionID, Confidence: callConfidence, Freshness: 1.0, TrustScore: callConfidence,
					Metadata: "{}", ValidFromRevisionID: 0,
				}); err == nil {
					counts.edges++
					viaEntry = true
					_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
						TargetKind: "edge", SourceKind: "file", FilePath: filePath,
						LineStart: callLine, LineEnd: callLine,
						ExtractorID: extractorID, ExtractorVersion: "1.0",
						Confidence: callConfidence, RevisionID: revisionID,
						AssertionKind: "text_contains", Assertion: string(assertion),
					})
					counts.evidence++
				}
			}
		}

		// Also create CALLS_ENDPOINT edge if we can extract a path from the URL —
		// but never for a genuine external host: matching a third-party call's
		// path onto a domain-internal endpoint node would misrepresent it as
		// a local contract (and would also hide it from FindUnmatchedHTTPCalls
		// via hasEndpoint, silently dropping it from HTTP reconcile).
		//
		// And never for a path that belongs to another service's host: a call to
		// http://sales-api:8080/orders from a repo that exposes its own GET /orders
		// is not a call to that endpoint. Only a host that is this domain's own
		// service (an alias to one of its nodes, or a declared own host) keeps the
		// local match; a path with no host is matched only to an endpoint that has
		// an owner.
		if endpointPath := extractPathFromURL(fact.Target); endpointPath != "" && !external && tgt.pathPattern == "" {
			endpointPath = basePrefix + endpointPath
			epNodeKey, epDisplayName := normalizeEndpointKey(domainKey, callMethod, endpointPath)
			// Only create edge if the endpoint node already exists (was exposed by another file)
			epID, err2 := g.store.GetNodeIDByKey(epNodeKey)
			if err2 == nil && pathOnly && (!g.endpointHasOwner(epID, "") || !g.endpointServed(epID)) {
				err2 = store.ErrNotFound
			}
			if err2 != nil && pathOnly {
				// No endpoint with an owner is known yet. A controller read later
				// in this batch, a gateway route or nobody of this repository
				// serves the path: the call is settled once the batch is resolved
				// (linkPendingCalls) and is never dropped for want of a target.
				if strings.Trim(endpointPath, "/") != "" && !pathHasInstanceValue(endpointPath) {
					g.queueCall(pendingCall{
						kind: "http_call", fromNodeKey: fromNodeKey, fromID: fromID,
						file: filePath, line: callLine, method: callMethod, path: endpointPath,
						assertion: string(assertion), extractorID: extractorID, viaEntry: viaEntry,
					})
					return g.skip(counts, "")
				}
				if viaEntry {
					return g.skipCode(counts, CodeCallViaEntry, "linked to the web entry point; no endpoint of its own to name")
				}
				return counts, g.unresolvedCall(filePath, epDisplayName, "a path with no host and no owning endpoint", CodeCallNotQueueable), nil
			}
			if err2 == nil && !pathOnly && !aliasLocal && !g.hostIsOwn(targetName) && !g.endpointHasOwner(epID, targetName) {
				// The endpoint exists here, but under another service's name.
				err2 = store.ErrNotFound
				if !g.detOn() {
					return g.skipCode(counts, CodeCallForeignEndpoint, "the endpoint exists under another service's name")
				}
			}
			if err2 != nil && g.detOn() {
				// Nothing in the graph exposes this path: the call names an
				// endpoint, and which one stays an open question.
				return counts, g.detNoteUnresolved(filePath, "http_call", epDisplayName, nil), nil
			}
			if err2 == nil {
				callEpEdgeKey := fromNodeKey + "->" + epNodeKey + ":CALLS_ENDPOINT"
				// The endpoint node was matched by method+path — a name
				// lookup, whatever the host turned out to be.
				epDerivation, epConfidence := "linked", 0.80
				if g.detOn() {
					epDerivation, epConfidence = "inferred", detNameMatchConfidence
				}
				_, err3 := g.store.UpsertEdge(store.EdgeRow{
					EdgeKey: callEpEdgeKey, FromNodeID: fromID, ToNodeID: epID,
					FromNodeKey: fromNodeKey, ToNodeKey: epNodeKey,
					EdgeType: "CALLS_ENDPOINT", DerivationKind: epDerivation, Active: true,
					LastSeenRevisionID: revisionID, Confidence: epConfidence, Freshness: 1.0, TrustScore: epConfidence,
					Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
				})
				if err3 == nil {
					counts.edges++
				}
				if _, err := g.resolverEdgeEvidence(callEpEdgeKey, validate.EvidenceInput{
					TargetKind: "edge", SourceKind: "file", FilePath: filePath,
					LineStart: callLine, LineEnd: callLine,
					ExtractorID: extractorID, ExtractorVersion: "1.0",
					Confidence: epConfidence, RevisionID: revisionID,
					AssertionKind: "text_contains", Assertion: string(assertion),
				}); err != nil {
					return counts, nil, err
				}
				counts.evidence++
				g.configEvidence(callEpEdgeKey, tgt.cfg, fact, fact.Method, epConfidence, revisionID, extractorID)
			}
		}

	case "call":
		// Method call — evidence for the call expression
		if fact.Method == "" && fact.Object == "" {
			return g.skip(counts, "")
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		if err := g.ensureNode(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath); err != nil {
			return counts, nil, err
		}

		assertion, _ := json.Marshal(map[string]any{
			"callee_object": fact.Object,
			"callee_method": fact.Method,
		})

		// Deterministic: the callee object is a NAME. Link it only when the
		// domain holds exactly one node that name can mean, and say so —
		// "inferred", never "hard". 0 or >1 candidates: no edge, no node, the
		// name is recorded on the extraction row instead.
		if g.detOn() {
			if fact.Object == "" {
				return g.skipCode(counts, CodeCallNoObject, "a deterministic call fact with no callee object")
			}
			cands, target, err := g.detUniqueTarget(domainKey, fact.Object, "code", []string{"provider", "controller", "module"})
			if err != nil {
				return counts, nil, err
			}
			if target == nil {
				return counts, g.detNoteUnresolved(filePath, "call", fact.Object, detCandidateKeys(cands)), nil
			}
			fromID, err := g.store.GetNodeIDByKey(fromNodeKey)
			if err != nil || fromID == target.NodeID {
				return g.skip(counts, "")
			}
			edgeKey := fromNodeKey + "->" + target.NodeKey + ":INJECTS"
			if g.detUpsertInferredEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: target.NodeID,
				FromNodeKey: fromNodeKey, ToNodeKey: target.NodeKey,
				EdgeType: "INJECTS", DerivationKind: "inferred", Active: true,
				LastSeenRevisionID: revisionID, Confidence: detNameMatchConfidence,
				Freshness: 1.0, TrustScore: detNameMatchConfidence,
				Metadata: "{}", ValidFromRevisionID: 0,
			}) {
				counts.edges++
			}
			// Legacy tolerates a failed evidence write here (`_, _ =`) — a
			// call whose INJECTS edge is missing is not an error. Keep that.
			_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: detNameMatchConfidence, RevisionID: revisionID,
				AssertionKind: "call_expression", Assertion: string(assertion),
			})
			counts.evidence++
			return g.skip(counts, "")
		}

		// Add evidence to existing edge — don't create edges from call facts alone
		if fact.Object != "" {
			toNodeKey := canonicalNodeKey("code:provider:" + domainKey + ":" + fact.Object)
			edgeKey := fromNodeKey + "->" + toNodeKey + ":INJECTS"
			// Only add evidence to existing edge — don't create edges from call facts alone
			_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: 0.80, RevisionID: revisionID,
				AssertionKind: "call_expression", Assertion: string(assertion),
			})
			counts.evidence++
		}

	case "member_call":
		// 3-level member chain: this.X.Y.method() — promote Y to USES_MODEL if it matches a known model
		if fact.To == "" {
			return g.skip(counts, "")
		}
		// Deterministic: the member is a NAME matched against the model nodes
		// the domain holds. Exactly one match links; anything else is recorded.
		if g.detOn() {
			cands, target, err := g.detUniqueTarget(domainKey, fact.To, "data", []string{"model"})
			if err != nil {
				return counts, nil, err
			}
			if target == nil {
				return counts, g.detNoteUnresolved(filePath, "member_call", fact.To, detCandidateKeys(cands)), nil
			}
			fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
			fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
			edgeKey := fromNodeKey + "->" + target.NodeKey + ":USES_MODEL"
			if g.detUpsertInferredEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: target.NodeID,
				FromNodeKey: fromNodeKey, ToNodeKey: target.NodeKey,
				EdgeType: "USES_MODEL", DerivationKind: "inferred", Active: true,
				LastSeenRevisionID: revisionID, Confidence: detNameMatchConfidence,
				Freshness: 1.0, TrustScore: detNameMatchConfidence,
				Metadata: "{}", ValidFromRevisionID: 0,
			}) {
				counts.edges++
			}
			assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
			if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: detNameMatchConfidence, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(assertion),
			}); err != nil {
				return counts, nil, err
			}
			counts.evidence++
			return g.skip(counts, "")
		}
		// Capitalize first letter to match model node naming
		candidateName := strings.ToUpper(fact.To[:1]) + fact.To[1:]
		modelKey := canonicalNodeKey("data:model:" + domainKey + ":" + candidateName)
		if modelID, err := g.store.GetNodeIDByKey(modelKey); err == nil {
			fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
			fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
			edgeKey := fromNodeKey + "->" + modelKey + ":USES_MODEL"
			_, err := g.store.UpsertEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: modelID,
				FromNodeKey: fromNodeKey, ToNodeKey: modelKey,
				EdgeType: "USES_MODEL", DerivationKind: "hard", Active: true,
				LastSeenRevisionID: revisionID, Confidence: 0.90, Freshness: 1.0, TrustScore: 0.90,
				Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
			})
			if err == nil {
				counts.edges++
			}
			assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
			if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: 0.90, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(assertion),
			}); err != nil {
				return counts, nil, err
			}
			counts.evidence++
		}
		// If not a known model, fact is kept as raw evidence but doesn't create an edge

	case "calls_service":
		// Explicit service call — creates CALLS_SERVICE edge.
		// If the target resolves to an in-domain code-layer node (DI provider/controller),
		// this is a local intra-service call — skip the edge entirely. Only truly external
		// or unresolvable targets get a CALLS_SERVICE edge.
		if fact.To == "" {
			return g.skip(counts, "")
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		// Deterministic: the call names a service. Look it up across the
		// service layer (a deployable peer) and the code layer (a local DI
		// provider) at once — a unique hit decides both the target and which
		// kind of edge this is; no hit, or several, and nothing is written.
		if g.detOn() {
			svcCands, err := g.detCandidates(domainKey, fact.To, "service", []string{"service", "external_system"})
			if err != nil {
				return counts, nil, err
			}
			codeCands, err := g.detCandidates(domainKey, fact.To, "code", []string{"provider", "controller", "module"})
			if err != nil {
				return counts, nil, err
			}
			cands := append(svcCands, codeCands...)
			if len(cands) != 1 {
				return counts, g.detNoteUnresolved(filePath, "calls_service", fact.To, detCandidateKeys(cands)), nil
			}
			target := cands[0]
			if target.NodeID == fromID {
				return g.skip(counts, "")
			}
			edgeType := "CALLS_SERVICE"
			if target.Layer == "code" {
				// A local provider is not a service boundary — the same
				// reading R7a applies in legacy mode.
				edgeType = "INJECTS"
			}
			edgeKey := fromNodeKey + "->" + target.NodeKey + ":" + edgeType
			if g.detUpsertInferredEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: target.NodeID,
				FromNodeKey: fromNodeKey, ToNodeKey: target.NodeKey,
				EdgeType: edgeType, DerivationKind: "inferred", Active: true,
				LastSeenRevisionID: revisionID, Confidence: detNameMatchConfidence,
				Freshness: 1.0, TrustScore: detNameMatchConfidence,
				Metadata: "{}", ValidFromRevisionID: 0,
			}) {
				counts.edges++
			}
			assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
			if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: detNameMatchConfidence, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(assertion),
			}); err != nil {
				return counts, nil, err
			}
			counts.evidence++
			return g.skip(counts, "")
		}

		toName := fact.To

		// R7a: resolve target using the real scan-index + alias resolution (same as
		// provides/injects handlers). If the target resolves to ANY in-domain code-layer
		// node, this is a local DI call — drop the edge. Using lookupCodeNode instead
		// of the old PascalCase heuristic catches path-keyed nodes like "arenaservice"
		// whose Name starts with a lowercase letter.
		// A file-less code:provider named like the callee is the twin an older
		// build minted for this very call, not a local class: retire it so it
		// cannot make the call look local, and the call lands on the service.
		g.retireProviderTwin(domainKey, fromNodeKey, toName)
		isLocal := lookupCodeNode(g, domainKey, toName)
		if !isLocal && len(toName) >= 3 && toName[0] == 'I' &&
			toName[1] >= 'A' && toName[1] <= 'Z' && toName[2] >= 'a' && toName[2] <= 'z' {
			// C# interface convention: "IScoreService" is local when "ScoreService" is.
			isLocal = lookupCodeNode(g, domainKey, toName[1:])
		}
		if isLocal {
			// Local call — not a service boundary. The dependency itself is still
			// real (service-locator patterns like GetRequiredService<T> never emit
			// an injects fact), so record INJECTS; idempotent when constructor
			// injection already created it. Import-map first: class names like
			// PrismaService collide across services.
			toKey, toID := g.resolveViaImportMapThenClassName(domainKey, revisionID, toName, g.currentFileImportMap)
			// By id: a class that calls its own method depends on nothing new,
			// whatever key the lookup named it by.
			if toID != 0 && toID != fromID {
				edgeKey := fromNodeKey + "->" + toKey + ":INJECTS"
				if _, err := g.store.UpsertEdge(store.EdgeRow{
					EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
					FromNodeKey: fromNodeKey, ToNodeKey: toKey,
					EdgeType: "INJECTS", DerivationKind: "inferred", Active: true,
					LastSeenRevisionID: revisionID, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
					Metadata: "{}", ValidFromRevisionID: 0,
				}); err == nil {
					counts.edges++
				}
				assertion, _ := json.Marshal(map[string]any{"substring": toName})
				if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
					TargetKind: "edge", SourceKind: "file", FilePath: filePath,
					ExtractorID: extractorID, ExtractorVersion: "1.0",
					Confidence: 0.9, RevisionID: revisionID,
					AssertionKind: "text_contains", Assertion: string(assertion),
				}); err != nil {
					return counts, nil, err
				}
				counts.evidence++
			}
			return g.skip(counts, "")
		}

		// The target must name something a service talks to over the network:
		// a host, a name the graph or the configuration knows, or a
		// class-shaped / hyphenated name the file neither imports nor defines
		// (networkPeer has the whole rule). A function, a member access, a file
		// name or an imported class is a code reference and mints nothing.
		peerKn := g.peerKnowledge(domainKey, filePath)
		if why, ok := g.graphQLOperationName(filePath, toName, peerKn.resolves); ok {
			return counts, &UnresolvedRef{
				FromFile: filePath, Kind: "calls_service", Target: toName, Reason: why, Code: CodeCallGQLOperation,
			}, nil
		}
		if ok, why := networkPeer(peerCallsService, toName, peerKn); !ok {
			return counts, &UnresolvedRef{
				FromFile: filePath, Kind: "calls_service", Target: toName, Reason: why,
			}, nil
		}

		// Try service layer first (service:service:domain:name)
		svcKey := canonicalNodeKey("service:service:" + domainKey + ":" + normalizePackageName(toName))
		toNodeKey := svcKey
		existingNode, _ := g.store.GetNodeByKey(svcKey)
		if existingNode != nil && (existingNode.Status == "stale" || existingNode.Status == "deleted") {
			existingNode = nil // a retired service is not there (callsServiceTargetKnown agrees)
		}
		callDeriv := "hard"
		var infraNode *store.NodeRow
		if existingNode == nil && bareIdentifierRe.MatchString(toName) {
			var ierr error
			if infraNode, ierr = g.infraNodeByName(domainKey, toName); ierr != nil {
				return counts, nil, ierr
			}
		}
		if infraNode != nil {
			// The name is an off-the-shelf piece of the domain's own
			// infrastructure (a declared cache, database or broker): the call
			// lands on it rather than on an invented external system.
			callDeriv = "linked"
			toNodeKey = infraNode.NodeKey
		} else if existingNode == nil {
			// Not one of the domain's own services: the call names a service
			// boundary, never a code provider. Land on the node an http_call
			// to the same host uses (a DNS-aliased service, else the domain's
			// external_system) so one callee is one node.
			callDeriv = "linked"
			toNodeKey = canonicalNodeKey("service:external_system:" + domainKey + ":" + toName)
			if aliases, err := g.store.ListAliasesByNormalized(strings.ToLower(toName), "dns"); err == nil && len(aliases) == 1 {
				if node, err := g.store.GetNodeByID(aliases[0].NodeID); err == nil && node.Layer == "service" {
					toNodeKey = node.NodeKey
				}
			}
		}
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, toName, "")

		edgeKey := fromNodeKey + "->" + toNodeKey + ":CALLS_SERVICE"
		confidence := fact.Confidence
		if confidence == 0 {
			confidence = 0.85
		}
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
			FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			EdgeType: "CALLS_SERVICE", DerivationKind: callDeriv, Active: true,
			LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}
		assertion, _ := json.Marshal(map[string]any{"substring": toName})
		if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: confidence, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.evidence++

	case "uses_model":
		// Explicit model usage — creates USES_MODEL edge
		if fact.To == "" {
			return g.skip(counts, "")
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)

		// Capitalize model name
		modelName := strings.ToUpper(fact.To[:1]) + fact.To[1:]
		modelKey := canonicalNodeKey("data:model:" + domainKey + ":" + modelName)
		modelID := g.ensureNodeID(domainKey, revisionID, modelKey, modelName, "")

		edgeKey := fromNodeKey + "->" + modelKey + ":USES_MODEL"
		confidence := fact.Confidence
		if confidence == 0 {
			confidence = 0.85
		}
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: modelID,
			FromNodeKey: fromNodeKey, ToNodeKey: modelKey,
			EdgeType: "USES_MODEL", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}
		assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
		if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: confidence, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.evidence++

	case "calls_endpoint":
		// Internal API call — creates CALLS_ENDPOINT edge
		if fact.Target == "" {
			return g.skip(counts, "")
		}
		if fact.Origin != configUseOrigin && isNonCallSiteFile(filePath) {
			return g.skipCode(counts, CodeCallNotCallSite, "a test, fixture, mock or config file is no call site")
		}
		// An absolute address is an outbound call to a host, not a route of
		// this domain (the headless sanitizer rewrites it the same way; a fact
		// that arrives through the MCP tools has seen no sanitizer). It goes
		// through the http_call path and its network-peer test.
		if t := strings.ToLower(cleanCallTarget(fact.Target)); strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
			fact.Kind = "http_call"
			return g.resolveOneFact(domainKey, revisionID, filePath, fact, known, includeDevDeps)
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		epKey, epName := normalizeEndpointKey(domainKey, fact.Method, fact.Target)
		// The path as this file writes it, and the line it stands on.
		ceSub, _, ceLine := g.siteAnchor(filePath, fact, fact.Method, fact.Target, fact.Target, "")
		ceRec := g.buildCallAddr(callAddrIn{file: filePath, line: ceLine, method: fact.Method, stated: fact.Target, target: fact.Target, tgt: httpTarget{target: fact.Target, pathOnly: true}})
		// Deterministic: link to an endpoint the graph already exposes. A call
		// to an endpoint nobody declares is a name with no target — recorded,
		// never minted (minting it is how a client's guess becomes a contract).
		if g.detOn() {
			existingID, err := g.store.GetNodeIDByKey(epKey)
			if err != nil {
				return counts, g.detNoteUnresolved(filePath, "calls_endpoint", epName, nil), nil
			}
			g.touchEndpoint(epKey)
			edgeKey := fromNodeKey + "->" + epKey + ":CALLS_ENDPOINT"
			if g.detUpsertInferredEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: existingID,
				FromNodeKey: fromNodeKey, ToNodeKey: epKey,
				EdgeType: "CALLS_ENDPOINT", DerivationKind: "inferred", Active: true,
				LastSeenRevisionID: revisionID, Confidence: detNameMatchConfidence,
				Freshness: 1.0, TrustScore: detNameMatchConfidence,
				Metadata: "{}", ValidFromRevisionID: 0,
			}) {
				counts.edges++
			}
			assertion := ceAssertionFor(fact, ceSub, ceRec)
			if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				LineStart: ceLine, LineEnd: ceLine,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: detNameMatchConfidence, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(assertion),
			}); err != nil {
				return counts, nil, err
			}
			counts.evidence++
			return g.skip(counts, "")
		}
		// An endpoint something of this repository serves is the target. Any
		// other path waits for the batch: a controller read later may serve it,
		// a gateway route may cover it, and what nobody serves is an outbound
		// call (linkPendingCalls).
		if id, nerr := g.store.GetNodeIDByKey(epKey); nerr != nil || !g.endpointHasOwner(id, "") || !g.endpointServed(id) {
			g.queueCall(pendingCall{
				kind: "calls_endpoint", fromNodeKey: fromNodeKey, fromID: fromID,
				file: filePath, line: ceLine, method: fact.Method, path: fact.Target,
				assertion: string(ceAssertionFor(fact, ceSub, ceRec)), extractorID: extractorID,
			})
			return g.skip(counts, "")
		}
		epID := g.ensureNodeID(domainKey, revisionID, epKey, epName, "")
		g.mergeBraceEndpointTwin(domainKey, fact.Method, fact.Target, epKey, epID)

		edgeKey := fromNodeKey + "->" + epKey + ":CALLS_ENDPOINT"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: epID,
			FromNodeKey: fromNodeKey, ToNodeKey: epKey,
			EdgeType: "CALLS_ENDPOINT", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.85, Freshness: 1.0, TrustScore: 0.85,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}
		assertion := ceAssertionFor(fact, ceSub, ceRec)
		if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			LineStart: ceLine, LineEnd: ceLine,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.85, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.evidence++

	case "provides":
		// Module registration — module CONTAINS controller/provider (fact schema contract).
		if fact.To == "" {
			return g.skipCode(counts, CodeFactNoTarget, "the fact names no target")
		}
		// Only @Module files declare containment. LLMs sometimes emit a spurious
		// self-provides in controller/provider files — those would create
		// self-CONTAINS edges that poison conflict/cycle detection.
		if fact.FromType != "" && fact.FromType != "module" {
			return g.skipCode(counts, CodeProvidesNotModule, "provides from a file that is not a module: only a module registers what it provides")
		}
		moduleType := fact.FromType
		if moduleType == "" {
			moduleType = "module"
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, moduleType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		if fromID == 0 {
			return g.skip(counts, "")
		}
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		// Import-map-first resolution (R8): look up the symbol in this file's import
		// declarations before falling back to class-name heuristics.  This makes
		// module CONTAINS edges deterministic and immune to same-class-name collisions
		// across services (e.g. four prisma.service.ts files in the domain).
		var toNodeKey string
		var toID int64
		derivation, confidence := "hard", fact.Confidence
		if confidence == 0 {
			confidence = 0.90
		}
		if g.detOn() {
			// A module listing a provider by NAME has not fixed which one it
			// means unless it also imported it. The legacy path would mint a
			// stem node out of the name and call the edge hard; deterministic
			// mode links only what already exists, and says "inferred" when
			// the name — not the source text — chose it.
			var cands []store.NodeRow
			var err error
			toNodeKey, toID, derivation, confidence, cands, err = g.detLinkTarget(domainKey, fact.To, g.currentFileImportMap)
			if err != nil {
				return counts, nil, err
			}
			if toID == 0 {
				return counts, g.detNoteUnresolved(filePath, "provides", fact.To, detCandidateKeys(cands)), nil
			}
		} else {
			toNodeKey, toID = g.resolveViaImportMapThenClassName(domainKey, revisionID, fact.To, g.currentFileImportMap)
			if toID == 0 {
				return counts, &UnresolvedRef{
					FromFile: filePath,
					Kind:     "provides",
					Target:   fact.To,
					Reason:   fmt.Sprintf("provides target %q not resolved to a code node", fact.To),
				}, nil
			}
		}

		if toID == fromID {
			return g.skipCode(counts, CodeSelfContains, "a provides that would make a node contain itself") // self-CONTAINS is never meaningful
		}
		edgeKey := fromNodeKey + "->" + toNodeKey + ":CONTAINS"
		row := store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
			FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			EdgeType: "CONTAINS", DerivationKind: derivation, Active: true,
			LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
			Metadata: "{}", ValidFromRevisionID: 0,
		}
		var err error
		if derivation == "inferred" {
			if g.detUpsertInferredEdge(row) {
				counts.edges++
			}
		} else if _, err = g.store.UpsertEdge(row); err == nil {
			counts.edges++
		}
		assertion, _ := json.Marshal(map[string]any{
			"provided": fact.To,
		})
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: confidence, RevisionID: revisionID,
			AssertionKind: "module_provides", Assertion: string(assertion),
		})
		counts.evidence++

	case "injects":
		// Constructor DI — creates INJECTS edge (stronger than import)
		if fact.To == "" {
			return g.skip(counts, "")
		}
		// R5: skip framework plumbing tokens that are never real application nodes.
		if frameworkInjectDenylist[strings.ToLower(fact.To)] {
			return g.skipCode(counts, CodeInjectsPlumbing, "a framework plumbing token, never an application node")
		}
		if !isPlausibleClassName(fact.To) {
			return g.skipCode(counts, CodeInjectsNotClass, "the injected name is not a plausible class name")
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")
		// Resolve injection target — import-map first (immune to same-class-name
		// collisions across services: each service's PrismaService resolves to ITS
		// file), then class-name / scan-index resolution.
		var toNodeKey string
		var toID int64
		derivation, confidence := "hard", 0.95
		if g.detOn() {
			// The constructor names a TYPE. If the file imported it, the
			// specifier says which one and the edge is construction; if it did
			// not, the name is a guess — and the legacy path answers a guess by
			// minting a stem node and calling the result hard.
			var cands []store.NodeRow
			var err error
			toNodeKey, toID, derivation, confidence, cands, err = g.detLinkTarget(domainKey, fact.To, g.currentFileImportMap)
			if err != nil {
				return counts, nil, err
			}
			if toID == 0 {
				return counts, g.detNoteUnresolved(filePath, "injects", fact.To, detCandidateKeys(cands)), nil
			}
		} else {
			toNodeKey, toID = g.resolveViaImportMapThenClassName(domainKey, revisionID, fact.To, g.currentFileImportMap)
			if toID == 0 {
				return g.skip(counts, "")
			}
		}
		if toID == fromID {
			return g.skip(counts, "")
		}

		edgeKey := fromNodeKey + "->" + toNodeKey + ":INJECTS"
		row := store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
			FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			EdgeType: "INJECTS", DerivationKind: derivation, Active: true,
			LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		}
		var err error
		if derivation == "inferred" {
			if g.detUpsertInferredEdge(row) {
				counts.edges++
			}
		} else if _, err = g.store.UpsertEdge(row); err == nil {
			counts.edges++
		}
		assertion, _ := json.Marshal(map[string]any{
			"injected": fact.To,
		})
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: confidence, RevisionID: revisionID,
			AssertionKind: "constructor_injection", Assertion: string(assertion),
		})
		counts.evidence++

	case "decorator":
		// Decorator — evidence for decorator on class/method
		if fact.Decorator == "" {
			return g.skip(counts, "")
		}
		assertion, _ := json.Marshal(map[string]any{
			"decorator_name": fact.Decorator,
			"target_name":    fact.From,
		})

		// Add evidence to the node (not edge)
		nodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		_, _ = g.resolverNodeEvidence(nodeKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.90, RevisionID: revisionID,
			AssertionKind: "decorator", Assertion: string(assertion),
		})
		counts.evidence++

	case "produces":
		// Produces to topic/queue.
		code, detail := "", ""
		if isTestDoubleFile(filePath) {
			// A producer stated by a test or mock file is not architecture, whatever states it: the
			// parser, the model, both or the structural phase. The structural phase's domain-wide re-judge
			// of standing rows (rejudgeTestPathProducers) holds the same ruling, so a restored graph and a
			// fresh scan agree.
			code, detail = CodeProducerTestPath, "the producer call is in a test or mock file"
		} else if judgedProducer(filePath, fact) {
			_, code, detail = g.producerGate(filePath, fact)
		}
		if code != "" {
			if g.rc != nil {
				g.rc.noted = true
			}
			// Only a parser-only fact is stamped as the parser's: a pure model or ast+llm producer dropped for
			// its path keeps the origin that stated it, so the ledger says who stated what was dropped.
			if g.parserOnlyProducer(fact) {
				if g.rc != nil {
					g.rc.fact.Origin = OriginAST
				}
				fact.Origin = OriginAST
			}
			stage := StagePrecision
			if code == CodeProducesLocalSkipped {
				stage = StageResolve
			}
			g.noteFact(stage, filePath, fact, OutcomeDropped, code, detail)
			return counts, nil, nil
		}
		// A local transport word on the fact (websocket, SignalR, socket.io, in-process) and a C# SignalR push
		// fan out to clients without creating topics: the one rule of judgeFactChannel (channel_class.go).
		if v := judgeFactChannel(fact, filePath, g.channelFileImports(), false); v.LocalPush != "" {
			return g.skipCode(counts, CodeProducesLocalSkipped, v.LocalPush)
		}
		// A decorator whose argument is an imported constant — @Processor(MAIL_QUEUE)
		// rather than @Processor('mail') — yields a fact with no target. Carrying
		// on would name the topic `contract:topic:<domain>:`, which is not a
		// topic: it is one nameless node that every such decorator in the repo
		// collapses into, wired by hard 0.95 edges. One unresolved constant would
		// make every producer look like it publishes to the same place.
		//
		// In deterministic mode the file is queued as unresolved instead, which
		// is the honest answer and the one a reader can act on.
		if strings.TrimSpace(fact.To) == "" {
			return counts, g.detNoteUnresolved(filePath, "produces", "", nil), nil
		}
		if g.isFunctionNameTarget(filePath, fact.To) {
			return counts, g.detNoteUnresolved(filePath, "produces", fact.To, nil), nil
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		rawTo := fact.To
		var chanSrc *ConfigEntry
		fact.To, chanSrc = g.channelNameAndSource(filePath, fact.To)
		var dropChan bool
		if fact.To, dropChan = g.precisionChannel(filePath, rawTo, fact.To, chanSrc != nil, fact.Origin); dropChan {
			return g.skip(counts, "")
		}
		// Guard AFTER config resolution: a target like cfg["Kafka:Topics:Payments"]
		// is a config symbol that resolves to a real channel name above; what
		// must never become a topic is a resolved name that is a class, a
		// file, markup or shell text.
		if g.isCodeEntityNameTarget(domainKey, fact.To) {
			return counts, g.detNoteUnresolved(filePath, "produces", fact.To, nil), nil
		}
		toNodeKey := g.resolveTopicKey(domainKey, fact.To, revisionID)
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, fact.To, "")

		edgeKey := fromNodeKey + "->" + toNodeKey + ":PUBLISHES_TOPIC"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			FromNodeID: fromID, ToNodeID: toID,
			EdgeType: "PUBLISHES_TOPIC", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.95,
			Metadata: g.channelEdgeMetadata(fact, edgeKey, revisionID), ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}

		_, _ = g.resolverEdgeEvidence(edgeKey, g.channelEvidenceInput(filePath, fact, rawTo, extractorID, revisionID))
		counts.evidence++
		if chanSrc != nil && chanSrc.File != "" && chanSrc.Channel != "" {
			// the name came from configuration: the config row vouches for it too, and
			// when the config no longer says it, the edge goes (see RetireUnbackedByFiles)
			cfgAssertion, _ := json.Marshal(map[string]any{"substring": chanSrc.Channel, "config": chanSrc.Key})
			_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: chanSrc.File,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				ASTRule:    store.ConfigValueRule,
				Confidence: 0.9, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(cfgAssertion),
			})
			counts.evidence++
		}

	case "consumes":
		// Consumes from topic/queue.
		if strings.ToLower(fact.Transport) == "local" {
			return g.skipCode(counts, CodeConsumesLocalSkipped, "transport local")
		}
		// A decorator whose argument is an imported constant — @Processor(MAIL_QUEUE)
		// rather than @Processor('mail') — yields a fact with no target. Carrying
		// on would name the topic `contract:topic:<domain>:`, which is not a
		// topic: it is one nameless node that every such decorator in the repo
		// collapses into, wired by hard 0.95 edges. One unresolved constant would
		// make every producer look like it publishes to the same place.
		//
		// In deterministic mode the file is queued as unresolved instead, which
		// is the honest answer and the one a reader can act on.
		if strings.TrimSpace(fact.To) == "" {
			return counts, g.detNoteUnresolved(filePath, "consumes", "", nil), nil
		}
		if g.isFunctionNameTarget(filePath, fact.To) {
			return counts, g.detNoteUnresolved(filePath, "consumes", fact.To, nil), nil
		}
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		rawTo := fact.To
		var chanSrc *ConfigEntry
		fact.To, chanSrc = g.channelNameAndSource(filePath, fact.To)
		var dropChan bool
		if fact.To, dropChan = g.precisionChannel(filePath, rawTo, fact.To, chanSrc != nil, fact.Origin); dropChan {
			return g.skip(counts, "")
		}
		// Guard AFTER config resolution: a target like cfg["Kafka:Topics:Payments"]
		// is a config symbol that resolves to a real channel name above; what
		// must never become a topic is a resolved name that is a class, a
		// file, markup or shell text.
		if g.isCodeEntityNameTarget(domainKey, fact.To) {
			return counts, g.detNoteUnresolved(filePath, "consumes", fact.To, nil), nil
		}
		toNodeKey := g.resolveTopicKey(domainKey, fact.To, revisionID)
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, fact.To, "")

		edgeKey := fromNodeKey + "->" + toNodeKey + ":CONSUMES_TOPIC"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			FromNodeID: fromID,
			ToNodeID:   toID,
			EdgeType:   "CONSUMES_TOPIC", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.95,
			Metadata: g.channelEdgeMetadata(fact, edgeKey, revisionID), ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}

		_, _ = g.resolverEdgeEvidence(edgeKey, g.channelEvidenceInput(filePath, fact, rawTo, extractorID, revisionID))
		counts.evidence++
		if chanSrc != nil && chanSrc.File != "" && chanSrc.Channel != "" {
			// the name came from configuration: the config row vouches for it too, and
			// when the config no longer says it, the edge goes (see RetireUnbackedByFiles)
			cfgAssertion, _ := json.Marshal(map[string]any{"substring": chanSrc.Channel, "config": chanSrc.Key})
			_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: chanSrc.File,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				ASTRule:    store.ConfigValueRule,
				Confidence: 0.9, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(cfgAssertion),
			})
			counts.evidence++
		}

	case "endpoint":
		path := endpointFactPath(fact)
		// A route the config pass read is the file's own text, not a model claim.
		modelOnly := !g.detOn() && extractorID == "chronicle-scan" && fact.Origin != configUseOrigin
		// The file vouches for the path it shows; a prefix declared elsewhere is
		// vouched for by the second evidence row below.
		inFile := path
		if len(fact.PrefixSites) > 0 && fact.InFilePath != "" {
			inFile = fact.InFilePath
		}
		assertion, unsupported := g.endpointAssertion(filePath, inFile, fact.Method, fact.Line, modelOnly)
		if unsupported {
			counts.unsupportedEndpoints++
		}
		composed := fact.Origin == configUseOrigin && fact.EvidenceText != ""
		if composed {
			// A route the config pass composed from declarations: the line
			// that declares it is what this file shows.
			assertion, _ = json.Marshal(verify.TextAssertion{Substring: fact.EvidenceText})
		}
		// the record of the endpoint: what the route site writes and what the layers in front of it add; an
		// endpoint that did not pass through the composer (a documented route, a gateway route) has its path as
		// the document says it and nothing of layers
		addr := fact.Addr
		if addr == nil {
			a := declaredOnlyAddr(path)
			addr = &a
		}
		assertion = withAddr(assertion, addr.record(fact.Method))
		if strings.HasPrefix(fact.Reason, gqlFieldReason) {
			assertion = withDerived(assertion, fact.Reason)
		}

		// Endpoint — contract node + evidence
		fromNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, inferNameFromPath(filePath), filePath)
		g.registerNodeAlias(fromID, inferNameFromPath(filePath), "file_stem")

		toNodeKey, endpointName := normalizeEndpointKey(domainKey, fact.Method, path)
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, endpointName, "")
		g.mergeBraceEndpointTwin(domainKey, fact.Method, path, toNodeKey, toID)

		edgeKey := fromNodeKey + "->" + toNodeKey + ":EXPOSES_ENDPOINT"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			FromNodeID: fromID,
			ToNodeID:   toID,
			EdgeType:   "EXPOSES_ENDPOINT", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.95,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}

		input := validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.90, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}
		if modelOnly || composed {
			input.LineStart, input.LineEnd = fact.Line, fact.Line
		}
		_, _ = g.resolverEdgeEvidence(edgeKey, input)
		counts.evidence++
		counts.evidence += g.routePrefixEvidence(edgeKey, fact, extractorID, revisionID, addr.record(fact.Method))

	case "declares_channel":
		// A channel declared by infrastructure code (terraform, CDK, compose):
		// the contract node exists although nothing in this repository produces
		// to it or consumes from it.
		if strings.TrimSpace(fact.To) == "" {
			return g.skip(counts, "")
		}
		nodeKey := g.resolveTopicKey(domainKey, fact.To, revisionID)
		g.ensureNodeID(domainKey, revisionID, nodeKey, fact.To, "")
		assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
		_, _ = g.resolverNodeEvidence(nodeKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		})
		counts.nodes++
		counts.evidence++

	case "model":
		// A pydantic schema, the declarative base, a JPA @Embeddable or
		// @MappedSuperclass, an abstract or proxy Django model, a DTO record
		// persist nothing: no data model.
		if why := g.precisionModel(filePath, fact.To); why != "" {
			g.precisionResolve(filePath, OutcomeDropped, CodeModelNotPersisted, "model "+fact.To, why)
			return g.skip(counts, "")
		}
		// Data model — node + USES_MODEL edge from source file
		nodeKey := canonicalNodeKey("data:model:" + domainKey + ":" + fact.To)
		modelID := g.ensureNodeID(domainKey, revisionID, nodeKey, fact.To, "")

		// prisma_model assertions only verify against Prisma schema syntax
		// (`model X { ... }`). Models can also be defined in EF DbContexts,
		// entity classes, etc. — for those, assert the model name as literal
		// text so creation-time verification matches the actual source.
		assertionKind := "prisma_model"
		var assertion []byte
		if strings.HasSuffix(filePath, ".prisma") {
			assertion, _ = json.Marshal(map[string]any{
				"model": fact.To,
			})
		} else {
			assertionKind = "text_contains"
			assertion, _ = json.Marshal(map[string]any{
				"substring": fact.To,
			})
		}
		_, _ = g.resolverNodeEvidence(nodeKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: assertionKind, Assertion: string(assertion),
		})
		counts.nodes++
		counts.evidence++

		// "model" means this file DEFINES the model (prisma schema, EF DbContext,
		// entity class). Usage is a separate "uses_model" fact — defining a model
		// must not create a USES_MODEL edge from the declaring file.
		_ = modelID

	case "enum":
		// Enum/type defined in schema — data:enum node
		nodeKey := canonicalNodeKey("data:enum:" + domainKey + ":" + fact.To)
		g.ensureNodeID(domainKey, revisionID, nodeKey, fact.To, "")
		assertion, _ := json.Marshal(map[string]any{"enum": fact.To})
		_, _ = g.resolverNodeEvidence(nodeKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: "schema_enum", Assertion: string(assertion),
		})
		counts.nodes++
		counts.evidence++

	case "model_relation":
		// Relationship between models, or model→enum field reference
		if fact.From == "" || fact.To == "" {
			return g.skipCode(counts, CodeFactNoTarget, "the fact names no source or no target")
		}
		fromNodeKey := canonicalNodeKey("data:model:" + domainKey + ":" + fact.From)
		// Determine target type: check if To is an enum (by fact.ToType or existing node)
		var toNodeKey string
		if fact.ToType == "enum" {
			toNodeKey = canonicalNodeKey("data:enum:" + domainKey + ":" + fact.To)
		} else {
			// Check if an enum node already exists with this name
			enumKey := canonicalNodeKey("data:enum:" + domainKey + ":" + fact.To)
			if _, err := g.store.GetNodeIDByKey(enumKey); err == nil {
				toNodeKey = enumKey
			} else {
				toNodeKey = canonicalNodeKey("data:model:" + domainKey + ":" + fact.To)
			}
		}
		fromID := g.ensureNodeID(domainKey, revisionID, fromNodeKey, fact.From, "")
		toID := g.ensureNodeID(domainKey, revisionID, toNodeKey, fact.To, "")
		edgeKey := fromNodeKey + "->" + toNodeKey + ":REFERENCES_MODEL"
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: fromID, ToNodeID: toID,
			FromNodeKey: fromNodeKey, ToNodeKey: toNodeKey,
			EdgeType: "REFERENCES_MODEL", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.95,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		})
		if err == nil {
			counts.edges++
		}
		assertion, _ := json.Marshal(map[string]any{"substring": fact.To})
		if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.evidence++

	case "model_field":
		// Field of a data model (deterministic, from schema AST) — data:field
		// node + HAS_FIELD edge from the owning model. Key uses '/' between
		// model and field: NormalizeNodeKey preserves slashes, so the key is
		// stable however the agent later spells it.
		if fact.From == "" || fact.To == "" {
			return g.skip(counts, "")
		}
		modelKey := canonicalNodeKey("data:model:" + domainKey + ":" + fact.From)
		fieldKey := canonicalNodeKey("data:field:" + domainKey + ":" + validate.NormalizeName(fact.From) + "/" + validate.NormalizeName(fact.To))
		fieldName := fact.From + "." + fact.To

		modelID := g.ensureNodeID(domainKey, revisionID, modelKey, fact.From, "")
		fieldID := g.ensureNodeID(domainKey, revisionID, fieldKey, fieldName, "")
		if fact.ToType != "" {
			if node, err := g.store.GetNodeByKey(fieldKey); err == nil && (node.Metadata == "" || node.Metadata == "{}") {
				meta, _ := json.Marshal(map[string]string{"field_type": fact.ToType, "model": fact.From})
				node.Metadata = string(meta)
				node.LastSeenRevisionID = revisionID
				g.store.UpsertNode(*node)
			}
		}

		fieldEdgeKey := modelKey + "->" + fieldKey + ":HAS_FIELD"
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: fieldEdgeKey, FromNodeID: modelID, ToNodeID: fieldID,
			FromNodeKey: modelKey, ToNodeKey: fieldKey,
			EdgeType: "HAS_FIELD", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.95,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		}); err == nil {
			counts.edges++
		}
		fieldAssertion, _ := json.Marshal(map[string]any{"substring": fact.To})
		_, _ = g.resolverNodeEvidence(fieldKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(fieldAssertion),
		})
		if _, err := g.resolverEdgeEvidence(fieldEdgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.95, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(fieldAssertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.nodes++
		counts.evidence += 2

	case "field_usage":
		// Code reads/writes a specific persisted field (LLM-refined precision).
		// Only accepted when the owning MODEL already exists — no phantom
		// fields from hallucinated models. method: "write" → WRITES_FIELD,
		// anything else → READS_FIELD.
		fieldOwner := fact.Target
		fieldName := fact.To
		if fieldOwner == "" && strings.Contains(fact.To, ".") {
			parts := strings.SplitN(fact.To, ".", 2)
			fieldOwner, fieldName = parts[0], parts[1]
		}
		if fieldOwner == "" || fieldName == "" {
			return g.skip(counts, "")
		}
		ownerKey := canonicalNodeKey("data:model:" + domainKey + ":" + fieldOwner)
		if _, err := g.store.GetNodeIDByKey(ownerKey); err != nil {
			// Unknown model — skip silently (agent hallucination guard).
			return g.skip(counts, "")
		}
		usageFromKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		usageFromID := g.ensureNodeID(domainKey, revisionID, usageFromKey, inferNameFromPath(filePath), filePath)
		fKey := canonicalNodeKey("data:field:" + domainKey + ":" + validate.NormalizeName(fieldOwner) + "/" + validate.NormalizeName(fieldName))
		fID := g.ensureNodeID(domainKey, revisionID, fKey, fieldOwner+"."+fieldName, "")

		usageEdgeType := "READS_FIELD"
		if strings.EqualFold(fact.Method, "write") {
			usageEdgeType = "WRITES_FIELD"
		}
		usageConfidence := fact.Confidence
		if usageConfidence == 0 {
			usageConfidence = 0.85
		}
		usageEdgeKey := usageFromKey + "->" + fKey + ":" + usageEdgeType
		if _, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: usageEdgeKey, FromNodeID: usageFromID, ToNodeID: fID,
			FromNodeKey: usageFromKey, ToNodeKey: fKey,
			EdgeType: usageEdgeType, DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: usageConfidence, Freshness: 1.0, TrustScore: usageConfidence,
			Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
		}); err == nil {
			counts.edges++
		}
		usageAssertion, _ := json.Marshal(map[string]any{"substring": fieldName})
		if _, err := g.resolverEdgeEvidence(usageEdgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: usageConfidence, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(usageAssertion),
		}); err != nil {
			return counts, nil, err
		}
		counts.evidence++

	case "flow":
		// Business flow / use case — creates flow node + edges to triggers and requirements
		if fact.FlowName == "" {
			return g.skip(counts, "")
		}
		triggerKind, triggerKey, triggerName, triggerSubstr, flowKey := g.classifyFlowTrigger(domainKey, revisionID, fact.Trigger, fact.FlowName)
		metaJSON := mergeFlowMetadata("", fact, triggerKind)
		if existing, gerr := g.store.GetNodeByKey(flowKey); gerr == nil && existing != nil {
			// Claim the derived node: the traced name, file path, and steps metadata win.
			mergedMeta := mergeFlowMetadata(existing.Metadata, fact, triggerKind)
			if existing.Name != fact.FlowName || existing.FilePath == "" || existing.Metadata != mergedMeta {
				existing.Name = fact.FlowName
				if existing.FilePath == "" {
					existing.FilePath = filePath
				}
				existing.Metadata = mergedMeta
				existing.LastSeenRevisionID = revisionID
				if _, uerr := g.store.UpsertNode(*existing); uerr != nil {
					return counts, nil, uerr
				}
			}
		} else {
			if err := g.ensureNode(domainKey, revisionID, flowKey, fact.FlowName, filePath); err != nil {
				return counts, nil, err
			}
			if created, gerr := g.store.GetNodeByKey(flowKey); gerr == nil && created != nil && metaJSON != "{}" {
				created.Metadata = metaJSON
				created.LastSeenRevisionID = revisionID
				if _, uerr := g.store.UpsertNode(*created); uerr != nil {
					return counts, nil, uerr
				}
			}
		}
		counts.nodes++

		// Evidence: the orchestrating method exists in the file.
		methodName := fact.Method
		if methodName == "" {
			methodName = fact.FlowName
		}
		assertion, _ := json.Marshal(map[string]any{
			"substring": methodName,
		})
		_, _ = g.resolverNodeEvidence(flowKey, validate.EvidenceInput{
			TargetKind: "node", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: 0.85, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: string(assertion),
		})
		counts.evidence++

		flowID, _ := g.store.GetNodeIDByKey(flowKey)

		// Trigger → TRIGGERS_FLOW edge (typed endpoint OR async topic/queue trigger).
		if fact.Trigger != "" && flowID != 0 {
			triggerID := g.ensureNodeID(domainKey, revisionID, triggerKey, triggerName, "")
			edgeKey := triggerKey + "->" + flowKey + ":TRIGGERS_FLOW"
			_, err := g.store.UpsertEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: triggerID, ToNodeID: flowID,
				FromNodeKey: triggerKey, ToNodeKey: flowKey,
				EdgeType: "TRIGGERS_FLOW", DerivationKind: "hard", Active: true,
				LastSeenRevisionID: revisionID, Confidence: 0.85, Freshness: 1.0, TrustScore: 0.85,
				Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
			})
			if err == nil {
				counts.edges++
			}
			triggerAssertion, _ := json.Marshal(map[string]any{"substring": triggerSubstr})
			if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: "file", FilePath: filePath,
				ExtractorID: extractorID, ExtractorVersion: "1.0",
				Confidence: 0.85, RevisionID: revisionID,
				AssertionKind: "text_contains", Assertion: string(triggerAssertion),
			}); err != nil {
				return counts, nil, err
			}
			counts.evidence++
		}

		// Retire any stale derive_flows-only REQUIRES edges on this claimed flow before
		// recording the traced REQUIRES edges.
		if flowID != 0 {
			g.retireDerivedFlowRequires(flowID)
		}

		// Requirements → REQUIRES edges: validate against existing Phase-1 domain nodes
		// (never mint phantom provider nodes from unverified LLM names).
		if flowID != 0 && len(fact.Requires) > 0 {
			domainNodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
			seenReq := make(map[string]bool, len(fact.Requires))
			for _, req := range fact.Requires {
				target, ok := resolveFlowRequiredNode(domainNodes, domainKey, req)
				if !ok {
					counts.unresolvedRequires = append(counts.unresolvedRequires, UnresolvedRef{
						FromFile: filePath, Kind: "flow_requires", Target: req,
						Reason: "flow " + fact.FlowName + " requires a name that matches no single node of the domain; no REQUIRES edge was made",
					})
					continue
				}
				if seenReq[target.NodeKey] {
					continue
				}
				seenReq[target.NodeKey] = true
				edgeKey := flowKey + "->" + target.NodeKey + ":REQUIRES"
				_, err := g.store.UpsertEdge(store.EdgeRow{
					EdgeKey: edgeKey, FromNodeID: flowID, ToNodeID: target.NodeID,
					FromNodeKey: flowKey, ToNodeKey: target.NodeKey,
					EdgeType: "REQUIRES", DerivationKind: "hard", Active: true,
					LastSeenRevisionID: revisionID, Confidence: 0.85, Freshness: 1.0, TrustScore: 0.85,
					Metadata: "{}", ValidFromRevisionID: 0, // legacy mode: update in place, don't close+reopen on duplicate
				})
				if err == nil {
					counts.edges++
				}

				anchor := req
				if strings.Contains(anchor, ":") && target.Name != "" {
					anchor = target.Name
				}
				reqAssertion, _ := json.Marshal(map[string]any{
					"substring": anchor,
				})
				_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
					TargetKind: "edge", SourceKind: "file", FilePath: filePath,
					ExtractorID: extractorID, ExtractorVersion: "1.0",
					Confidence: 0.80, RevisionID: revisionID,
					AssertionKind: "text_contains", Assertion: string(reqAssertion),
				})
				counts.evidence++
			}
		}
	case "delegates":
		// Record delegation — creates obligation for delegated file if not already scanned
		if fact.To == "" {
			return g.skip(counts, "")
		}
		delegatedFile := fact.To
		if !strings.HasPrefix(delegatedFile, "/") {
			delegatedFile = filepath.Join(filepath.Dir(filePath), fact.To)
		}
		// Create obligation if not already satisfied
		if revisionID > 0 {
			g.store.CreateObligation(revisionID, domainKey, "scan_file", delegatedFile, "delegation from "+filePath)
		}
		return counts, &UnresolvedRef{
			FromFile: filePath,
			Kind:     "delegation",
			Target:   delegatedFile,
			Reason:   fmt.Sprintf("delegates to %s via %s — ensure this file is also scanned", delegatedFile, fact.Method),
		}, nil

	case "parent":
		// Parent container relationship — creates CONTAINS edge from parent to child
		if fact.To == "" {
			return g.skip(counts, "")
		}
		// Entity/schema files live in the data layer — their models are graph
		// nodes already; a code-layer CONTAINS for the defining file is noise.
		if fact.FromType == "model" || fact.FromType == "schema" {
			return g.skip(counts, "")
		}

		// Child = the file being scanned
		childNodeKey := g.ownFileKey(domainKey, filePath, fact.FromType)
		childID := g.ensureNodeID(domainKey, revisionID, childNodeKey, inferNameFromPath(filePath), filePath)

		// Find parent node by name in the domain
		parentNode := g.findNodeByNameInDomain(domainKey, fact.To)
		if parentNode != nil && parentNode.NodeType == "external_system" {
			// A placeholder for one of the domain's own services is not the
			// parent: the service is.
			if svc := g.ownServiceByName(domainKey, parentNode.Name); svc != nil {
				parentNode = svc
			}
		}
		if parentNode == nil {
			// Parent not found — store a discovery warning
			g.store.AddDiscovery(store.Discovery{
				DomainKey:    domainKey,
				Category:     "missing_edge",
				Title:        "Parent node not found: " + fact.To,
				Description:  fmt.Sprintf("File %s declares parent %q but no node with that name exists in domain %s", filePath, fact.To, domainKey),
				Source:       "system",
				Confidence:   0.5,
				RelatedNodes: fmt.Sprintf("[%q]", childNodeKey),
			})
			return counts, &UnresolvedRef{
				FromFile: filePath,
				Kind:     "parent",
				Target:   fact.To,
				Reason:   fmt.Sprintf("parent node %q not found in domain %s", fact.To, domainKey),
			}, nil
		}

		// Self-reference guard
		if parentNode.NodeKey == childNodeKey {
			g.store.AddDiscovery(store.Discovery{
				DomainKey:   domainKey,
				Category:    "correction",
				Title:       "Self-referencing parent: " + fact.To,
				Description: fmt.Sprintf("File %s declares itself as its own parent — skipping", filePath),
				Source:      "system",
				Confidence:  0.3,
			})
			return g.skipCode(counts, CodeParentSelf, "a file declared as its own parent")
		}

		// Create CONTAINS edge: parent → child
		edgeKey := parentNode.NodeKey + "->" + childNodeKey + ":CONTAINS"
		confidence := fact.Confidence
		if confidence == 0 {
			confidence = 0.85
		}
		_, err := g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: parentNode.NodeID, ToNodeID: childID,
			FromNodeKey: parentNode.NodeKey, ToNodeKey: childNodeKey,
			EdgeType: "CONTAINS", DerivationKind: "hard", Active: true,
			LastSeenRevisionID: revisionID, Confidence: confidence, Freshness: 1.0, TrustScore: confidence,
			Metadata: "{}", ValidFromRevisionID: 0,
		})
		if err == nil {
			counts.edges++
		}

		// Store evidence with reason
		reason := fact.Reason
		if reason == "" {
			reason = "parent container"
		}
		assertion, _ := json.Marshal(map[string]any{
			"parent": fact.To,
			"reason": reason,
		})
		_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: filePath,
			ExtractorID: extractorID, ExtractorVersion: "1.0",
			Confidence: confidence, RevisionID: revisionID,
			AssertionKind: "parent_declaration", Assertion: string(assertion),
		})
		counts.evidence++

	case "declares_service":
		// Create a service-layer node for a deployable service (from package.json, Dockerfile, etc.)
		if fact.To == "" {
			return g.skip(counts, "")
		}
		nodeKey := declaredServiceKey(domainKey, fact)
		g.ownServices = nil // whatever this declares, the table is read again

		// A deploy manifest (fly.toml, docker-compose, Dockerfile, k8s) says
		// where a service RUNS, not that one exists: three fly.*.toml beside
		// one package.json are one service with three deployments. An
		// off-the-shelf image (postgres, redis) is infrastructure; a name that
		// matches a package-declared service merges below like any twin; a
		// name that matches nothing attaches to the package service of the
		// same directory (or, for a single-app file, the nearest ancestor
		// directory) as a deployment alias; only when there is no package
		// service at all does the deploy file mint one — marked declared_by
		// deploy, so ownership and diagrams rank it below a package manifest.
		deploy := IsDeployManifest(filePath)
		if deploy {
			if infraType := InfraTypeForDeployName(fact.To); infraType != "" {
				counts.nodes += g.ensureDeployInfra(domainKey, revisionID, fact.To, infraType, filePath)
				return g.skip(counts, "")
			}
			if g.findServiceByFlatName(domainKey, fact.To) == nil {
				if owner := g.packageServiceForDeployFile(domainKey, filePath); owner != nil {
					g.registerNodeAlias(owner.NodeID, fact.To, "deployment")
					g.noteEvidenceErr(g.addCreationEvidence(owner.NodeKey, revisionID, fact.To, filePath,
						"chronicle:resolve:declares_service", "service_declaration"))
					counts.evidence++
					return g.skip(counts, "")
				}
			}
		}

		// Same flattened identity = same service: a .csproj declaring
		// "ScoreboardApi" must attach to the manifest-declared
		// "scoreboard-api" node, not mint a twin (same policy as
		// mergeExternalSystemsIntoServices).
		if existing := g.findServiceByFlatName(domainKey, fact.To); existing != nil {
			nodeKey = existing.NodeKey
			g.registerNodeAlias(existing.NodeID, fact.To, "name")
			if existing.FilePath == "" && filePath != "" {
				existing.FilePath = filePath
				existing.LastSeenRevisionID = revisionID
				g.store.UpsertNode(*existing)
			}
			g.noteEvidenceErr(g.addCreationEvidence(nodeKey, revisionID, fact.To, filePath,
				"chronicle:resolve:declares_service", "service_declaration"))
			counts.evidence++
			counts.evidence += g.addDepsServiceEvidence(nodeKey, revisionID, filePath, extractorID, fact)
			g.markWorkspaceUnit(nodeKey, fact)
			return g.skip(counts, "")
		}

		id, err := g.UpsertNode(validate.NodeInput{
			NodeKey:   nodeKey,
			Layer:     "service",
			NodeType:  "service",
			DomainKey: domainKey,
			Name:      fact.To,
			FilePath:  filePath,
		}, revisionID)
		if err == nil && id > 0 {
			counts.nodes++
			if deploy {
				if n, e2 := g.store.GetNodeByKey(nodeKey); e2 == nil && n != nil {
					n.Metadata = `{"declared_by":"deploy"}`
					g.store.UpsertNode(*n)
				}
			}
			// Publisher alias-on-create: the merge branch above registers the
			// npm/declared name as an alias when attaching to an EXISTING
			// service (:1671); a freshly created node must get the same
			// alias immediately, not only if a later fact happens to merge
			// into it — otherwise cross-repo consumers can't resolve this
			// service by its declared name until some other fact re-merges it.
			g.registerNodeAlias(id, fact.To, "name")
			g.markWorkspaceUnit(nodeKey, fact)
		}
		// Evidence-first invariant (spec §1.2): the declaring file (package.json,
		// .csproj, …) is the evidence for this service node's existence.
		g.noteEvidenceErr(g.addCreationEvidence(nodeKey, revisionID, fact.To, filePath,
			"chronicle:resolve:declares_service", "service_declaration"))
		counts.evidence++
		counts.evidence += g.addDepsServiceEvidence(nodeKey, revisionID, filePath, extractorID, fact)
	}

	return counts, nil, nil
}

// packageServiceForDeployFile finds the package-declared service a deploy
// file deploys: the service whose package manifest sits in the deploy file's
// own directory, else — for a single-application file (fly.toml, Dockerfile,
// Procfile, a k8s object), never a multi-service compose file — the nearest
// ancestor directory's. nil when no package-declared service is in scope.
func (g *Graph) packageServiceForDeployFile(domainKey, deployFile string) *store.NodeRow {
	services, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service"})
	if err != nil {
		return nil
	}
	dir := strings.TrimPrefix(path.Dir(deployFile), ".")
	dir = strings.Trim(dir, "/")
	base := strings.ToLower(path.Base(deployFile))
	compose := strings.HasPrefix(base, "docker-compose") || strings.HasPrefix(base, "compose.")
	var best *store.NodeRow
	bestLen := -1
	for i := range services {
		n := &services[i]
		if n.Status != "active" || n.FilePath == "" || !IsPackageManifest(n.FilePath) {
			continue
		}
		sdir := strings.Trim(strings.TrimPrefix(path.Dir(n.FilePath), "."), "/")
		switch {
		case sdir == dir:
			return n
		case compose:
			continue
		case sdir == "" || strings.HasPrefix(dir, sdir+"/"):
			if len(sdir) > bestLen {
				best, bestLen = n, len(sdir)
			}
		}
	}
	return best
}

// ensureDeployInfra records an off-the-shelf image a deploy file names
// (postgres, redis, kafka) as the infra node it is, with the deploy file as
// evidence. Returns 1 when a node was created.
func (g *Graph) ensureDeployInfra(domainKey string, revisionID int64, name, infraType, filePath string) int {
	entry := manifest.InfraEntry{Name: name, Type: infraType}
	nodeKey := canonicalNodeKey(entry.InfraNodeKey(domainKey))
	created := 0
	if _, err := g.store.GetNodeIDByKey(nodeKey); err != nil {
		if id, err := g.UpsertNode(validate.NodeInput{
			NodeKey: nodeKey, Layer: "infra", NodeType: infraType, DomainKey: domainKey,
			Name: name, QualifiedName: name, FilePath: filePath, Metadata: ManifestInfraMetadata(infraType),
		}, revisionID); err == nil && id > 0 {
			created = 1
		}
	}
	g.noteEvidenceErr(g.addCreationEvidence(nodeKey, revisionID, name, filePath,
		"chronicle:resolve:declares_service", "service_declaration"))
	return created
}

// addDepsServiceEvidence anchors a service the deterministic deps pass
// declared to its manifest line (the publishes_package line). Model-declared
// services carry no such anchor and get nothing here.
func (g *Graph) addDepsServiceEvidence(nodeKey string, revisionID int64, filePath, extractorID string, fact Fact) int {
	if fact.Origin != depsOrigin {
		return 0
	}
	kind, assertion := buildManifestLineAssertion(fact)
	if _, err := g.resolverNodeEvidence(nodeKey, validate.EvidenceInput{
		TargetKind: "node", SourceKind: "file", FilePath: filePath,
		LineStart: fact.Line, LineEnd: fact.Line, // a row of its own beside the creation evidence
		ExtractorID: extractorID, ExtractorVersion: "1.0",
		Confidence: 1.0, RevisionID: revisionID,
		AssertionKind: kind, Assertion: assertion,
	}); err != nil {
		g.noteEvidenceErr(err)
		return 0
	}
	return 1
}

// registerNodeAlias stores a name as an alias for a node.
func (g *Graph) registerNodeAlias(nodeID int64, alias, aliasKind string) {
	if alias == "" || nodeID == 0 {
		return
	}
	g.store.AddAlias(store.AliasRow{
		NodeID:     nodeID,
		Alias:      alias,
		AliasKind:  aliasKind,
		Confidence: 0.9,
	})
}

// resolveTopicKey finds an existing topic node by normalized name, or creates a canonical key.
//
// Merge policy (R7c):
//   - Names that differ ONLY in punctuation (dots vs dashes vs underscores) are treated
//     as the same topic: "battle.result" == "battle-result" == "battle_result".
//   - Names that differ alphabetically (adding/removing letters, e.g. "battle-result" vs
//     "battle-results") are DISTINCT topics — no plural/singular fusion.
//   - DO NOT remove version suffixes — order.created.v2 is a different topic.
//
// Since SQ-Contract 3 the canonical key rule already collapses the separator
// variants ("battle.result" and "battle_result" both key as "battle-result").
// The punctuation-stripping search below still earns its place: it also
// catches a separator-less spelling ("battleresult") that no rule can split.
func (g *Graph) resolveTopicKey(domainKey, topicName string, revisionID int64) string {
	normalized := strings.ToLower(strings.ReplaceAll(topicName, " ", "-"))
	canonicalKey := canonicalNodeKey("contract:topic:" + domainKey + ":" + normalized)

	// Check if exact key exists
	if n, _ := g.store.GetNodeByKey(canonicalKey); n != nil {
		return canonicalKey
	}

	// Punctuation-only match: dots, dashes, underscores are interchangeable separators.
	// "battle.result" → stripped: "battleresult"; "battle-result" → "battleresult" → same.
	// "battle-results" → "battleresults" ≠ "battleresult" → distinct (not merged).
	strippedNew := strings.NewReplacer(".", "", "-", "", "_", "").Replace(normalized)

	// Search existing topics for a punctuation-only match.
	existingTopics, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "topic"})
	for _, n := range existingTopics {
		existingName := strings.TrimPrefix(n.NodeKey, "contract:topic:"+domainKey+":")
		strippedExisting := strings.NewReplacer(".", "", "-", "", "_", "").Replace(existingName)
		if strippedExisting == strippedNew {
			return n.NodeKey // reuse the existing canonical key
		}
	}

	return canonicalKey // No match — create new
}

// findNodeByNameInDomain searches for an existing node by name within a domain.
// Tries exact match first, then normalized match (strip dots/dashes/underscores, case-insensitive).
// e.g. "arena.module" matches "ArenaModule", "tom-api" matches "TomApi".
func (g *Graph) findNodeByNameInDomain(domainKey, name string) *store.NodeRow {
	nodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
	lower := strings.ToLower(name)

	// Exact case-insensitive match first
	for _, n := range nodes {
		if n.Status != "deleted" && strings.ToLower(n.Name) == lower {
			return &n
		}
	}

	// Normalized match: strip separators, or compare as words.
	for _, n := range nodes {
		if n.Status != "deleted" && sameNameLoosely(n.Name, name) {
			return &n
		}
	}

	return nil
}

// stripSeparators is the original loose-name normaliser: lower-case with the
// separators (. - _ space) removed, so "oauth2.service" == "OAuth2Service" and
// "kafkajs.client" == "KafkaJSClient".
func stripSeparators(s string) string {
	s = strings.ToLower(s)
	for _, sep := range []string{".", "-", "_", " "} {
		s = strings.ReplaceAll(s, sep, "")
	}
	return s
}

// sameNameLoosely reports whether two names are the same name in different
// spellings: equal with separators stripped (the original rule, which
// camel-case splitting cannot express: "KafkaJSClient" is not "kafka-js-client"
// to a splitter but is "kafkajs.client" to a stripper), or equal as the words
// validate.NormalizeName splits them into. Either is enough; the stripped form
// is the original behaviour and stays a subset of what matches.
func sameNameLoosely(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if stripSeparators(a) == stripSeparators(b) {
		return true
	}
	return validate.NormalizeName(a) == validate.NormalizeName(b)
}

var flowEndpointVerbs = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true,
	"HEAD": true, "OPTIONS": true, "ALL": true, "ANY": true,
	"WS": true, "RPC": true, "GRPC": true,
	"QUERY": true, "MUTATION": true, "SUBSCRIPTION": true,
}

// flowEventVerbs introduce an explicit asynchronous trigger ("CONSUME
// orders.created"). Only these, an explicit topic:/queue:/event: prefix, a
// contract:topic|queue key, or a name that matches a known topic/queue make a
// trigger a topic. Anything else ("UI /dashboard", "SSE /x", "CRON 0 * * * *")
// is an entry point exactly as it was before: first token is the method, the
// rest the path.
var flowEventVerbs = map[string]string{
	"CONSUME": "topic", "SUBSCRIBE": "topic", "LISTEN": "topic", "EVENT": "topic",
	"TOPIC": "topic", "QUEUE": "queue",
}

func (g *Graph) classifyFlowTrigger(domainKey string, revisionID int64, rawTrigger, flowName string) (triggerKind, triggerKey, triggerName, triggerSubstr, flowKey string) {
	raw := strings.TrimSpace(rawTrigger)
	if raw == "" {
		raw = strings.TrimSpace(flowName)
	}
	lower := strings.ToLower(raw)

	// Explicit contract:topic: / contract:queue: node keys.
	if strings.HasPrefix(lower, "contract:topic:") || strings.HasPrefix(lower, "contract:queue:") {
		if n, err := g.store.GetNodeByKey(canonicalNodeKey(raw)); err == nil && n != nil {
			prefix := "contract:" + n.NodeType + ":" + domainKey + ":"
			suffix := strings.TrimPrefix(n.NodeKey, prefix)
			return n.NodeType, n.NodeKey, n.Name, n.Name, canonicalNodeKey("flow:use_case:" + domainKey + ":" + n.NodeType + ":" + suffix)
		}
	}
	explicitAsyncKind := ""
	cleanAsync := raw
	for _, prefix := range []string{"topic:", "queue:", "event:"} {
		if strings.HasPrefix(lower, prefix) {
			explicitAsyncKind = strings.TrimSuffix(prefix, ":")
			if explicitAsyncKind == "event" {
				explicitAsyncKind = "topic"
			}
			cleanAsync = strings.TrimSpace(raw[len(prefix):])
			break
		}
	}
	firstTok, rest := "", ""
	if parts := strings.SplitN(raw, " ", 2); len(parts) == 2 {
		firstTok, rest = parts[0], strings.TrimSpace(parts[1])
	}
	if explicitAsyncKind == "" && rest != "" {
		if k, ok := flowEventVerbs[strings.ToUpper(firstTok)]; ok {
			explicitAsyncKind, cleanAsync = k, rest
		}
	}

	if explicitAsyncKind == "" {
		// A HTTP-ish verb is an entry point outright. Otherwise a name that
		// positively resolves to a known topic or queue is that topic/queue.
		if !flowEndpointVerbs[strings.ToUpper(firstTok)] {
			if kind, key, name, flow, ok := g.knownAsyncTrigger(domainKey, raw, revisionID); ok {
				return kind, key, name, raw, flow
			}
		}
		// Entry point, as before this classifier existed: "POST /tom/arm" is
		// method + path, a bare path is a GET, and an unfamiliar first token
		// ("UI", "SSE", "CRON") is still taken as the method.
		triggerMethod, triggerPath := "GET", raw
		if rest != "" {
			triggerMethod, triggerPath = firstTok, rest
		}
		epKey, epName := normalizeEndpointKey(domainKey, triggerMethod, triggerPath)
		suffix := strings.TrimPrefix(epKey, "contract:endpoint:"+domainKey+":")
		return "endpoint", epKey, epName, triggerPath, canonicalNodeKey("flow:use_case:" + domainKey + ":" + suffix)
	}

	// Explicit async trigger: bind onto the real contract when there is one.
	if explicitAsyncKind != "queue" {
		if kind, key, name, flow, ok := g.knownTopic(domainKey, cleanAsync, revisionID); ok {
			return kind, key, name, cleanAsync, flow
		}
	}
	if kind, key, name, flow, ok := g.knownQueue(domainKey, cleanAsync); ok {
		return kind, key, name, cleanAsync, flow
	}
	if explicitAsyncKind == "queue" {
		slug := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(cleanAsync), " ", "-"))
		qKey := canonicalNodeKey("contract:queue:" + domainKey + ":" + slug)
		return "queue", qKey, cleanAsync, cleanAsync, canonicalNodeKey("flow:use_case:" + domainKey + ":queue:" + slug)
	}
	tKey := g.resolveTopicKey(domainKey, cleanAsync, revisionID)
	suffix := strings.TrimPrefix(tKey, "contract:topic:"+domainKey+":")
	return "topic", tKey, cleanAsync, cleanAsync, canonicalNodeKey("flow:use_case:" + domainKey + ":topic:" + suffix)
}

// knownAsyncTrigger resolves name to an existing topic or queue of the domain.
func (g *Graph) knownAsyncTrigger(domainKey, name string, revisionID int64) (kind, key, nodeName, flow string, ok bool) {
	if kind, key, nodeName, flow, ok = g.knownTopic(domainKey, name, revisionID); ok {
		return
	}
	return g.knownQueue(domainKey, name)
}

func (g *Graph) knownTopic(domainKey, name string, revisionID int64) (kind, key, nodeName, flow string, ok bool) {
	tKey := g.resolveTopicKey(domainKey, name, revisionID)
	existing, err := g.store.GetNodeByKey(tKey)
	if err != nil || existing == nil || existing.Status == "deleted" {
		return "", "", "", "", false
	}
	suffix := strings.TrimPrefix(existing.NodeKey, "contract:topic:"+domainKey+":")
	return "topic", existing.NodeKey, existing.Name, canonicalNodeKey("flow:use_case:" + domainKey + ":topic:" + suffix), true
}

func (g *Graph) knownQueue(domainKey, name string) (kind, key, nodeName, flow string, ok bool) {
	queues, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "queue"})
	for _, qn := range queues {
		if qn.Status == "deleted" {
			continue
		}
		if strings.EqualFold(qn.Name, name) || sameNameLoosely(qn.Name, name) {
			suffix := strings.TrimPrefix(qn.NodeKey, "contract:queue:"+domainKey+":")
			return "queue", qn.NodeKey, qn.Name, canonicalNodeKey("flow:use_case:" + domainKey + ":queue:" + suffix), true
		}
	}
	return "", "", "", "", false
}

func mergeFlowMetadata(existingMeta string, fact Fact, triggerKind string) string {
	meta := map[string]any{}
	if s := strings.TrimSpace(existingMeta); s != "" && s != "{}" {
		_ = json.Unmarshal([]byte(s), &meta)
	}
	delete(meta, "requires_mode")
	delete(meta, "controller_endpoints")
	if fact.Method != "" {
		meta["method"] = fact.Method
	}
	if fact.Trigger != "" {
		meta["trigger"] = fact.Trigger
	}
	if triggerKind != "" {
		meta["trigger_kind"] = triggerKind
	}
	if len(fact.Steps) > 0 {
		meta["steps"] = fact.Steps
	}
	if len(meta) == 0 {
		return "{}"
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func (g *Graph) retireDerivedFlowRequires(flowID int64) {
	active := true
	edges, err := g.store.ListEdges(store.EdgeFilter{EdgeType: "REQUIRES", FromNodeID: flowID, Active: &active})
	if err != nil {
		return
	}
	for _, e := range edges {
		evs, err := g.store.ListEvidenceByEdge(e.EdgeID)
		if err != nil || len(evs) == 0 {
			continue
		}
		onlyDerived := true
		for _, ev := range evs {
			if isNonDerivedLiveEvidence(ev) {
				onlyDerived = false
				break
			}
		}
		if onlyDerived {
			_ = g.store.DeactivateEdge(e.EdgeID, "replaced by traced flow")
		}
	}
}

func resolveFlowRequiredNode(nodes []store.NodeRow, domainKey, raw string) (store.NodeRow, bool) {
	req := strings.TrimSpace(raw)
	if req == "" {
		return store.NodeRow{}, false
	}
	candidates := make([]store.NodeRow, 0, len(nodes))
	for _, n := range nodes {
		if n.Status == "deleted" || n.Layer == "flow" || strings.HasPrefix(n.NodeKey, "flow:") {
			continue
		}
		candidates = append(candidates, n)
	}
	// Tier 1: exact NodeKey match.
	canon := canonicalNodeKey(req)
	for _, n := range candidates {
		if n.NodeKey == req || n.NodeKey == canon {
			return n, true
		}
	}
	// Tier 2: exact case-insensitive Name match (prefer non-external code/service nodes).
	var nameMatches []store.NodeRow
	for _, n := range candidates {
		if strings.EqualFold(n.Name, req) {
			nameMatches = append(nameMatches, n)
		}
	}
	if len(nameMatches) == 1 {
		return nameMatches[0], true
	}
	if len(nameMatches) > 1 {
		// Prefer a live (non-external) node, then a code/service node; the key
		// only breaks a tie between candidates equal on both.
		rank := func(n store.NodeRow) int {
			r := 0
			if n.Status != "external" {
				r += 2
			}
			if n.Layer == "code" || n.Layer == "service" {
				r++
			}
			return r
		}
		best := nameMatches[0]
		for _, m := range nameMatches[1:] {
			if rank(m) > rank(best) || (rank(m) == rank(best) && m.NodeKey < best.NodeKey) {
				best = m
			}
		}
		return best, true
	}
	// Tier 3: unambiguous normalized name or key-tail match within domainKey.
	normReq := validate.NormalizeName(req)
	if normReq == "" {
		return store.NodeRow{}, false
	}
	var normMatches []store.NodeRow
	for _, n := range candidates {
		tail := n.NodeKey
		if i := strings.LastIndex(tail, ":"); i >= 0 {
			tail = tail[i+1:]
		}
		if strings.TrimPrefix(n.NodeKey, "code:provider:"+domainKey+":") == strings.ToLower(req) ||
			validate.NormalizeName(n.Name) == normReq || sameNameLoosely(n.Name, req) ||
			validate.NormalizeName(tail) == normReq || sameNameLoosely(tail, req) {
			normMatches = append(normMatches, n)
		}
	}
	if len(normMatches) == 1 {
		return normMatches[0], true
	}
	return store.NodeRow{}, false
}

// ensureNodeID ensures a node exists and returns its ID.
// If the exact key doesn't exist but a stem-based node with the same name does,
// merges by updating the old node's key to the new path-based key.
func (g *Graph) ensureNodeID(domainKey string, revisionID int64, nodeKey, name, filePath string) int64 {
	id := g.ensureNodeIDInner(domainKey, revisionID, nodeKey, name, filePath)
	if strings.HasPrefix(nodeKey, "service:service:") {
		g.ownServices = nil // a service was declared or came back
	}
	if id != 0 && g.ensuredNodeIDs != nil {
		g.ensuredNodeIDs[id] = true
	}
	return id
}

func (g *Graph) ensureNodeIDInner(domainKey string, revisionID int64, nodeKey, name, filePath string) int64 {
	// SQ-Contract 3: the single chokepoint every resolve-pipeline key flows
	// through, so it is where the canonical spelling is enforced. Callers
	// already build canonical keys via canonicalNodeKey; this is the guard
	// that keeps a future caller from writing a second spelling.
	nodeKey = canonicalNodeKey(nodeKey)

	// A key with nothing after the last colon names no entity. It reaches here
	// when a fact's target was empty and the caller built the key anyway —
	// `data:model:<domain>:` from a prisma fact whose name never arrived, or
	// `contract:topic:<domain>:` from a decorator whose argument was an
	// imported constant. canonicalNodeKey cannot save it: NormalizeNodeKey
	// rejects it and the malformed key is returned unchanged.
	//
	// The node that follows is worse than nothing. It is nameless, it is a
	// single node every such fact in the domain collapses into, and it collects
	// hard edges — so one unresolved decorator makes every producer in the repo
	// look like it publishes to the same topic. Refusing leaves the fact
	// unresolved, which is a state the graph already knows how to report.
	if qualifiedNameOf(nodeKey) == "" {
		return 0
	}

	if keeper := g.foldedFileNode(nodeKey, filePath); keeper != nil {
		key, err := g.ensureFoldedFileNode(domainKey, revisionID, nodeKey, filePath, keeper)
		if err != nil {
			g.noteEvidenceErr(fmt.Errorf("%s: %w", CodeFileNodeRedirect, err))
			return 0
		}
		nodeKey = key
		if filePath != "" {
			filePath = keeper.FilePath
		}
	}

	g.touchEndpoint(nodeKey)

	id, err := g.store.GetNodeIDByKey(nodeKey)
	if err == nil {
		// Patch FilePath if the existing node has none and we have one
		if filePath != "" {
			if existing, e2 := g.store.GetNodeByKey(nodeKey); e2 == nil && existing.FilePath == "" {
				existing.FilePath = filePath
				existing.LastSeenRevisionID = revisionID
				g.store.UpsertNode(*existing)
			}
		}
		// Re-assert a node the file being resolved still declares.
		//
		// Under the replacement contract a file's rows survive only by being
		// handed back, and creation evidence was written once, on the run that
		// minted the node. That was survivable only while the row named no file
		// and so fell outside every supersede scope. It stops being survivable
		// the moment such a row names a file — and it was never right for a
		// node that has a file of its own: re-extracting a CHANGED file did not
		// hand its own creation row back, so the contract retired the node
		// while the file still declared it. Edit a controller and it vanished
		// from the graph.
		//
		// The condition is "this node's file is the file being resolved". An
		// import target is somebody else's node: attributing an observation of
		// it to the importer would file the row under the wrong file's keep
		// set, and the target's own resolve re-asserts it anyway.
		//
		// AddEvidence dedups, so this re-observes the existing row rather than
		// writing a second one, and detNoteEvidenceID puts its id in the keep
		// set. Deterministic mode only: that is where the contract applies.
		if g.det != nil && g.det.currentFile != "" &&
			(filePath == "" || filePath == g.det.currentFile) {
			g.noteEvidenceErr(g.addCreationEvidence(nodeKey, revisionID, name, filePath,
				"chronicle:resolve:ensure_node", "referenced_entity"))
		}
		// The model's path has the same hole. The row that says "this file is
		// this node" is anchored at the file, so it goes stale when the file
		// is read again (headless.Run, the snapshot build), and it was written
		// only on the run that minted the node. A file that still states facts
		// then kept its node on a stale row: active in the live database for
		// as long as nothing recomputed it, stale in a replay of the journal.
		// The reading that names the node states the row again. Only a row
		// that is not live is touched, so an unchanged resolve writes nothing.
		if g.det == nil && filePath != "" && filePath == g.currentFilePath && g.ownCreationRowLapsed(id, filePath) {
			g.noteEvidenceErr(g.addCreationEvidenceAs(nodeKey, revisionID, name, filePath,
				"chronicle:resolve:ensure_node", "referenced_entity",
				"unverified", "stated by the reading of the file"))
		}
		return id
	}

	// Key doesn't exist — but this file may already have a node under a
	// DIFFERENT type. A code node's key embeds from_type, so a file that gains
	// a @Controller where it had @Injectable asks for a new key for a path that
	// is already spoken for. Minting one leaves two active nodes for one file:
	// inbound edges keep pointing at the old type while the new facts land on
	// the new one, and impact answers about whichever half the caller happened
	// to reach.
	//
	// The node moves instead. It keeps its id, its evidence and its edges — the
	// file is the same file; only what it turned out to be has changed — and
	// RekeyNode carries layer and node_type across with the key.
	if filePath != "" && isCodeKey(nodeKey) {
		if existing := g.activeCodeNodeForFile(domainKey, nodeKey, filePath); existing != nil && existing.NodeKey != nodeKey {
			// The node keeps the real path of its file when the caller only
			// had the specifier's extension-less spelling of it.
			if existing.FilePath != "" && inferPathKey(existing.FilePath) == filePath {
				filePath = existing.FilePath
			}
			g.noteEvidenceErr(g.store.RekeyNode(existing.NodeID, existing.NodeKey, nodeKey, filePath, revisionID))
			g.noteEvidenceErr(g.recordFileNodeRekey(existing.NodeID, existing.NodeKey, nodeKey, filePath))
			g.detResetNameIndex()
			g.retypeImportEdges(existing.NodeID, revisionID)
			// The moved node needs its existence re-asserted under the new key
			// in THIS run, like any other node the file still declares: the row
			// that justified it was written for the old key and this run does
			// not hand it back, so the replacement contract would retire the
			// node it just moved.
			if g.det != nil && g.det.currentFile == filePath {
				g.noteEvidenceErr(g.addCreationEvidence(nodeKey, revisionID, name, filePath,
					"chronicle:resolve:ensure_node", "referenced_entity"))
			}
			return existing.NodeID
		}
	}

	// Or a stem-based node with the same name: an import fact created a node
	// from a class name (stem key) before the actual file was scanned (path
	// key).
	if filePath != "" && name != "" {
		existing := g.findNodeByNameInDomain(domainKey, name)
		// A package is file-less by nature, not a class waiting for its file:
		// ws.ts is not the npm package "ws".
		if existing != nil && existing.Layer == "code" && existing.FilePath == "" && existing.NodeType != "package" {
			// Found a stem-based node — merge by re-keying it (node + edge keys)
			// through the instrumented store method so the rewrite is journaled.
			g.noteEvidenceErr(g.store.RekeyNode(existing.NodeID, existing.NodeKey, nodeKey, filePath, revisionID))
			// The node kept its id but answers to a new key: anything the
			// deterministic name index cached about it now points at a key
			// that no longer exists.
			g.detResetNameIndex()
			g.retypeImportEdges(existing.NodeID, revisionID)
			return existing.NodeID
		}
	}

	// A reference with no file of its own (an injected class name, a target
	// named by another file) that matches a code node which HAS a file is that
	// node: minting a path-less twin beside it would split its edges between
	// two cards for one class (the LLM scan of the fixture drew
	// `odds-producer` twice — once from its file, once from main()).
	//
	// A package key is not such a reference. It names a package, and a source
	// file that happens to share the name (the manifest is "voice-service",
	// a helper is voice-service.ts) is another thing: handing the file's node
	// back put the manifest's PUBLISHES edge on the file, under an edge key
	// and a journal event that name a package node nobody wrote.
	if filePath == "" && name != "" && isCodeKey(nodeKey) && extractNodeType(nodeKey) != "package" {
		if existing := g.findNodeByNameInDomain(domainKey, name); existing != nil &&
			existing.Layer == "code" && existing.FilePath != "" && existing.Status == "active" {
			g.registerNodeAlias(existing.NodeID, name, "name")
			return existing.NodeID
		}
	}

	// ensureNodeID's int-only signature predates the journal; evidence-write
	// failures surface via the accumulator so the enclosing resolve tx aborts.
	g.noteEvidenceErr(g.ensureNode(domainKey, revisionID, nodeKey, name, filePath))
	id, _ = g.store.GetNodeIDByKey(nodeKey)
	if id > 0 && filePath != "" {
		g.registerClassNameAliases(id, inferNameFromPath(filePath))
	}
	return id
}

// ResolvableFiles lists the files a scan resolve of revisionID would read
// answers for: its own rows plus readings of other revisions at the current
// blob (an interrupted run resumed under the same or a new revision). Callers
// that retire what a re-read file no longer states need them beside the files
// they sent themselves: a file read before the cut states its facts just as
// one read now.
func (g *Graph) ResolvableFiles(domainKey string, revisionID int64) ([]string, error) {
	return g.resolvableFiles(domainKey, revisionID, false)
}

// ResolvableStatingFiles is ResolvableFiles without the files whose only
// waiting rows are phase-2 flow readings: a flow reading adds facts to a file
// but does not restate it, so adopting it must not stale what the file's other
// readings vouch for.
func (g *Graph) ResolvableStatingFiles(domainKey string, revisionID int64) ([]string, error) {
	return g.resolvableFiles(domainKey, revisionID, true)
}

func (g *Graph) resolvableFiles(domainKey string, revisionID int64, skipFlowOnly bool) ([]string, error) {
	wantBlob, err := g.currentBlobsOfExtractedFiles(domainKey)
	if err != nil {
		return nil, err
	}
	rows, err := g.store.ListResolvableExtractions(revisionID, domainKey, wantBlob)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		if skipFlowOnly && r.ExtractionRole == "flow" {
			continue
		}
		if !seen[r.FilePath] {
			seen[r.FilePath] = true
			out = append(out, r.FilePath)
		}
	}
	sort.Strings(out)
	return out, nil
}

// currentBlobsOfExtractedFiles returns the git blob of the on-disk content of
// every file that has a scan row waiting to be resolved, keyed by repo-relative
// path — the tree being scanned, as ListResolvableExtractions wants it. A file
// that cannot be read is absent from the map, so no other revision's reading of
// it is borrowed.
func (g *Graph) currentBlobsOfExtractedFiles(domainKey string) (map[string]string, error) {
	files, err := g.store.ExtractedFilePaths(domainKey)
	if err != nil {
		return nil, err
	}
	root := ProjectRoot()
	cfg := domainScanScope(root, domainKey)
	want := make(map[string]string, len(files))
	for _, f := range files {
		if !InScope(f, cfg) {
			continue
		}
		if blob, berr := g.treeBlob(f); berr == nil {
			want[f] = blob
		}
	}
	return want, nil
}

// domainScanScope is the domain's current scan scope as discovery applies it:
// its own include/exclude when the manifest declares it, the merged view for an
// unknown domain, nil (everything) when there is no manifest.
func domainScanScope(root, domainKey string) *manifest.ScanConfig {
	m, err := manifest.LoadFile(filepath.Join(paths.DirAt(root), "chronicle.domain.yaml"))
	if err != nil || m == nil {
		return nil
	}
	if cfg, ok := m.ScanConfigFor(domainKey); ok {
		return cfg
	}
	merged := m.MergedScanConfig()
	return &merged
}

// blobForEvidenceFile computes the git blob of filePath's current on-disk
// content for a creation-evidence row — "" for a file-less (synthetic)
// entity, same convention as store.EvidenceRow.BlobSHA generally. Reads
// relative to ProjectRoot(), the same root chronicle_file_groups and the
// file_extracted handlers' own blob computation already use.
//
// Memoized for the lifetime of one DETERMINISTIC resolve pass (g.det, which
// detBegin scopes to exactly one ResolveExtractionsWithOptions call and
// discards when it returns — see resolve_deterministic.go): a rules-pack
// backlog drain or a file with many facts calls addCreationEvidence /
// addEdgeCreationEvidence repeatedly for the SAME file, and re-reading +
// re-hashing it every time would be pure waste within that one pass. Outside
// a deterministic pass (legacy/agent-scan mode, where g.det is nil) this
// hashes directly on every call — correct, just not memoized; those callers
// are not the many-facts-per-file hot path the cache exists for.
func (g *Graph) blobForEvidenceFile(filePath string) string {
	if filePath == "" {
		return ""
	}
	if g.det != nil {
		if b, ok := g.det.blobCache[filePath]; ok {
			return b
		}
	}
	blob, _ := g.currentBlob(filePath)
	if g.det != nil {
		if g.det.blobCache == nil {
			g.det.blobCache = map[string]string{}
		}
		g.det.blobCache[filePath] = blob
	}
	return blob
}

// addCreationEvidence records why an auto-created node exists. Every creation
// path must call it — the evidence-first invariant: no active entity without
// at least one evidence row. A missing node (creation failed upstream) is
// tolerated as before; a failed evidence WRITE is returned — it journals an
// event, and a dropped journal event corrupts replay.
func (g *Graph) addCreationEvidence(nodeKey string, revisionID int64, name, filePath, extractorID, assertionKind string) error {
	return g.addCreationEvidenceAs(nodeKey, revisionID, name, filePath, extractorID, assertionKind, "", "")
}

// addCreationEvidenceAs is addCreationEvidence that also states the row's
// verification (see addEdgeCreationEvidenceAs); "" leaves an existing row's
// verification as it is.
func (g *Graph) addCreationEvidenceAs(nodeKey string, revisionID int64, name, filePath, extractorID, assertionKind, verification, verificationReason string) error {
	if n := g.foldedFileNode(nodeKey, filePath); n != nil {
		nodeKey = n.NodeKey
	}
	id, err := g.store.GetNodeIDByKey(nodeKey)
	if err != nil {
		return nil
	}
	sourceKind := "file"
	locator := filePath
	evidenceFile := filePath
	if filePath == "" {
		sourceKind = "synthetic"
		locator = nodeKey
		// A node with no file of its OWN is still asserted BY one: an endpoint
		// is an address rather than a file, but some controller declares it,
		// and when that controller is deleted or drops the route the endpoint
		// stops being asserted by anything.
		//
		// Saying so requires the row to name the declaring file, because the
		// replacement contract is scoped by it: SupersedeEvidenceNotIn closes
		// "rows of this extractor on this file that the resolve did not hand
		// back". A row with no file_path is in no file's scope, so it was
		// never closed — the endpoint stayed active with valid evidence after
		// its only declaration was gone, and impact kept reporting it.
		//
		// Only inside a file's own resolve. A post-pass (derived flows,
		// service containment) runs with no open extraction and really is
		// nobody's observation; detStampEvidence makes the same distinction
		// for the same reason, and detNoteEvidenceID already files this row's
		// id under currentFile, so the keep set protects it on re-extraction.
		if g.det != nil {
			evidenceFile = g.det.currentFile
		}
	}
	assertion, _ := json.Marshal(map[string]string{"kind": assertionKind, "name": name})
	extractorVersion, metadata := "1.0", "{}"
	sourceKind, extractorID, extractorVersion, metadata = g.detStampEvidence(sourceKind, extractorID, extractorVersion, metadata)
	metadata = g.stampModel(extractorID, metadata)
	evID, err := g.store.AddEvidence(store.EvidenceRow{
		TargetKind:          "node",
		NodeID:              id,
		SourceKind:          sourceKind,
		FilePath:            evidenceFile,
		Locator:             locator,
		ExtractorID:         extractorID,
		ExtractorVersion:    extractorVersion,
		Confidence:          0.6,
		AssertionKind:       assertionKind,
		Assertion:           string(assertion),
		Metadata:            metadata,
		ValidFromRevisionID: revisionID,
		BlobSHA:             g.blobForEvidenceFile(evidenceFile),
		VerificationStatus:  verification,
		VerificationReason:  verificationReason,
	})
	if err != nil {
		return fmt.Errorf("creation evidence for %s: %w", nodeKey, err)
	}
	g.detNoteEvidenceID(evID)
	// Coherence rule (journal P2 spec §2.1): node status is recomputed from
	// evidence after replay. AddEvidence's dedup-hit revalidates a stale row
	// back to valid — without a live-side recompute the node would stay stale
	// while replay recomputes it active (kafka/redis multi-revision case).
	if err := g.RecalculateNodeTrust(id); err != nil {
		return fmt.Errorf("recalculate trust for %s: %w", nodeKey, err)
	}
	return nil
}

// addEdgeCreationEvidence records why an auto-created edge exists — the edge
// counterpart of addCreationEvidence. Derived/synthetic edges (no source file)
// get source_kind "synthetic" with the edge key as locator. A missing edge is
// tolerated as before; a failed evidence WRITE is returned (journal integrity).
func (g *Graph) addEdgeCreationEvidence(edgeKey string, revisionID int64, filePath, extractorID, assertionKind, assertion string) error {
	return g.addEdgeCreationEvidenceAs(edgeKey, revisionID, filePath, extractorID, assertionKind, assertion, "", "")
}

// addEdgeCreationEvidenceAs is addEdgeCreationEvidence that also states the
// row's verification. A pass that states its row again after the row's file
// changed states a new claim: what a verifier said of the old one (the file
// was missing, the text was gone) is not said of it. "" leaves the
// verification of an existing row as it is.
func (g *Graph) addEdgeCreationEvidenceAs(edgeKey string, revisionID int64, filePath, extractorID, assertionKind, assertion, verification, verificationReason string) error {
	edgeKey = g.redirectFoldedEdgeKey(edgeKey)
	edge, err := g.store.GetEdgeByKey(edgeKey)
	if err != nil {
		return nil
	}
	sourceKind := "file"
	locator := filePath
	if filePath == "" {
		sourceKind = "synthetic"
		locator = edgeKey
	}
	if assertion == "" {
		buf, _ := json.Marshal(map[string]string{"kind": assertionKind, "edge_key": edgeKey})
		assertion = string(buf)
	}
	extractorVersion, metadata := "1.0", "{}"
	sourceKind, extractorID, extractorVersion, metadata = g.detStampEvidence(sourceKind, extractorID, extractorVersion, metadata)
	metadata = g.stampModel(extractorID, metadata)
	evID, err := g.store.AddEvidence(store.EvidenceRow{
		TargetKind:          "edge",
		EdgeID:              edge.EdgeID,
		SourceKind:          sourceKind,
		FilePath:            filePath,
		Locator:             locator,
		ExtractorID:         extractorID,
		ExtractorVersion:    extractorVersion,
		Confidence:          0.6,
		AssertionKind:       assertionKind,
		Assertion:           assertion,
		Metadata:            metadata,
		ValidFromRevisionID: revisionID,
		BlobSHA:             g.blobForEvidenceFile(filePath),
		VerificationStatus:  verification,
		VerificationReason:  verificationReason,
	})
	if err != nil {
		return fmt.Errorf("creation evidence for %s: %w", edgeKey, err)
	}
	g.detNoteEvidenceID(evID)
	// Same coherence rule as addCreationEvidence: a dedup-hit revalidation must
	// recompute the owner's derived active/trust on the live side.
	if err := g.RecalculateEdgeTrust(edge.EdgeID); err != nil {
		return fmt.Errorf("recalculate trust for %s: %w", edgeKey, err)
	}
	return nil
}

func (g *Graph) ensureNode(domainKey string, revisionID int64, nodeKey, name, filePath string) error {
	// SQ-Contract 3 — same enforcement as ensureNodeID (see there).
	nodeKey = canonicalNodeKey(nodeKey)
	_, err := g.store.GetNodeIDByKey(nodeKey)
	if err != nil {
		parts := strings.SplitN(nodeKey, ":", 4)
		layer := "code"
		nodeType := "module"
		if len(parts) >= 2 {
			layer = parts[0]
			nodeType = parts[1]
		}
		// Last guard: a key built outside the fact loop with a type the
		// registry does not know still stores a registry type (the key keeps
		// its spelling; metadata says what was declared).
		metadata := "{}"
		if mapped, changed := NormalizeNodeType(g.reg, layer, nodeType); changed && mapped != nodeType {
			if b, err := json.Marshal(map[string]string{"declared_type": nodeType}); err == nil {
				metadata = string(b)
			}
			nodeType = mapped
		}
		supportKind := ""
		if nodeType == "provider" {
			supportKind = classifyProviderRole(name)
		}
		g.store.UpsertNode(store.NodeRow{
			NodeKey:            nodeKey,
			Layer:              layer,
			NodeType:           nodeType,
			DomainKey:          domainKey,
			Name:               name,
			FilePath:           filePath,
			Status:             "active",
			LastSeenRevisionID: revisionID,
			Confidence:         0.9,
			Freshness:          1.0,
			TrustScore:         0.9,
			Metadata:           metadata,
			SupportKind:        supportKind,
		})
		// A new node changes what a name can mean: drop the deterministic
		// name index so the next candidate lookup sees it. No-op outside a
		// deterministic resolve, and rare inside one (the third pass runs
		// against a base the first two passes already built).
		g.detResetNameIndex()
		return g.addCreationEvidence(nodeKey, revisionID, name, filePath,
			"chronicle:resolve:ensure_node", "referenced_entity")
	}
	return nil
}

// classifyProviderRole returns a support kind string for NestJS support providers
// identified by well-known name suffixes (guard, interceptor, pipe, middleware,
// filter, task, cron, processor). Gateway is intentionally excluded — it is an
// API entrypoint, not a support provider.
func classifyProviderRole(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, "guard"):
		return "guard"
	case strings.HasSuffix(lower, "interceptor"):
		return "interceptor"
	case strings.HasSuffix(lower, "pipe"):
		return "pipe"
	case strings.HasSuffix(lower, "middleware"):
		return "middleware"
	case strings.HasSuffix(lower, "filter"):
		return "filter"
	case strings.HasSuffix(lower, "task"):
		return "task"
	case strings.HasSuffix(lower, "cron"):
		return "cron"
	case strings.HasSuffix(lower, "processor"):
		return "processor"
	default:
		return ""
	}
}

// ownServiceByName returns the active service node of domainKey whose name is
// name up to separators (tom-api == tom_api), or nil. It is the rule
// mergeExternalSystemsIntoServices applies after the fact, asked while a call
// is being resolved. Two services that fold to the same name are no answer:
// which of them the host means is not decided here.
//
// The domain's services are read once per resolve; a service the resolve
// itself declares or revives drops the table (see ensureNodeID).
func (g *Graph) ownServiceByName(domainKey, name string) *store.NodeRow {
	want := flattenName(name)
	if want == "" {
		return nil
	}
	if g.ownServices == nil || g.ownServicesDomain != domainKey {
		nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service", Status: "active"})
		if err != nil {
			return nil
		}
		table := make(map[string]*store.NodeRow, len(nodes))
		for i := range nodes {
			k := flattenName(nodes[i].Name)
			if _, dup := table[k]; dup {
				table[k] = nil // ambiguous
				continue
			}
			table[k] = &nodes[i]
		}
		g.ownServices, g.ownServicesDomain = table, domainKey
	}
	return g.ownServices[want]
}

// mergeExternalSystemsIntoServices moves the edges of an external_system node
// onto the in-domain service node with the same normalized name, then removes
// the redundant external node. HTTP calls between a domain's own services are
// internal — minting an external system for them makes the C1 diagram show the
// system's own services as outsiders.
// Runs as a post-pass because service nodes (declares_service facts) may
// resolve after the http_call facts that referenced them.
//
// No active edge is left on the node it deletes: an edge whose twin on the
// service already exists is folded into the twin (its live evidence is restated
// there, then it is deactivated). An active edge with live evidence on a deleted
// node is a state the journal cannot replay: node status is derived from
// evidence, and the replayed node comes back.
func (g *Graph) mergeExternalSystemsIntoServices(domainKey string) {
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
	if err != nil {
		return
	}
	services := map[string]store.NodeRow{}
	var externals []store.NodeRow
	for _, n := range nodes {
		switch n.NodeType {
		case "service":
			// An active service wins the name over a retired one.
			if cur, ok := services[flattenName(n.Name)]; !ok || (cur.Status != "active" && n.Status == "active") {
				services[flattenName(n.Name)] = n
			}
		case "external_system":
			externals = append(externals, n)
		}
	}
	active := true
	for _, ext := range externals {
		svc, ok := services[flattenName(ext.Name)]
		if !ok || svc.Status == "stale" || svc.Status == "deleted" {
			continue
		}
		for _, f := range []store.EdgeFilter{
			{ToNodeID: ext.NodeID, Active: &active},
			{FromNodeID: ext.NodeID, Active: &active},
		} {
			edges, _ := g.store.ListEdges(f)
			for _, e := range edges {
				var r store.EdgeRepoint
				if e.ToNodeID == ext.NodeID {
					r.NewToNodeID, r.NewToNodeKey = svc.NodeID, svc.NodeKey
				} else {
					r.NewFromNodeID, r.NewFromNodeKey = svc.NodeID, svc.NodeKey
				}
				err := g.store.RepointEdge(e.EdgeID, r)
				if errors.Is(err, store.ErrEdgeKeyConflict) {
					err = g.foldEdgeInto(e, svc, e.ToNodeID == ext.NodeID)
				}
				g.noteEvidenceErr(err)
			}
		}
		if ext.Status != "deleted" {
			g.noteEvidenceErr(g.store.SetNodeStatus(ext.NodeID, "deleted"))
		}
	}
}

// foldEdgeInto merges dup, an edge on an external_system placeholder, into the
// edge of the same type that already exists on the service svc: dup's live
// evidence is restated on that edge (which is switched on again if it
// was retired) and dup is deactivated. toSide says which end of dup is the
// placeholder.
func (g *Graph) foldEdgeInto(dup store.EdgeRow, svc store.NodeRow, toSide bool) error {
	fromKey, toKey := dup.FromNodeKey, dup.ToNodeKey
	if toSide {
		toKey = svc.NodeKey
	} else {
		fromKey = svc.NodeKey
	}
	return g.store.FoldEdgeInto(dup, fromKey+"->"+toKey+":"+dup.EdgeType)
}

// materializeExternalEndpoints creates boundary endpoint nodes for HTTP calls
// whose target stayed an external system after the merge pass. A standalone
// repo calling GET http://jerry-api:3002/jerry/status knows the exact endpoint
// it depends on — dropping the path loses the contract. The endpoint is
// created with status="external" (defined elsewhere; federation resolves it
// to the owning repo). In-domain calls are unaffected: their external_system
// placeholders were merged and deleted by mergeExternalSystemsIntoServices.
func (g *Graph) materializeExternalEndpoints(domainKey string, revisionID int64) error {
	if len(g.pendingExtEndpoints) == 0 {
		return nil
	}
	externals, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "external_system", Status: "active"})
	if err != nil {
		return nil
	}
	extKeys := make(map[string]bool, len(externals))
	for _, n := range externals {
		extKeys[n.NodeKey] = true
	}
	// a placeholder service of the domain (status external) is a target of the same kind
	for _, p := range g.pendingExtEndpoints {
		if p.Placeholder && !extKeys[p.ToNodeKey] {
			if n, err := g.store.GetNodeByKey(p.ToNodeKey); err == nil && n != nil && n.Status == "external" {
				extKeys[p.ToNodeKey] = true
			}
		}
	}
	if len(extKeys) == 0 {
		g.pendingExtEndpoints = nil
		return nil
	}

	dynamicByEdge := map[string][]map[string]string{}
	for _, p := range g.pendingExtEndpoints {
		// Skip targets that turned out to be in-domain services — their
		// endpoints exist locally and resolved (or will reconcile) normally.
		if !extKeys[p.ToNodeKey] {
			continue
		}
		// Only static paths become contract nodes. ID-bearing URLs
		// (/users/abc-123) need LLM parameterization (/users/:id) in the
		// endpoint_reconcile phase — a literal ID baked into an endpoint
		// key is garbage, not a contract. The concrete call is preserved in
		// CALLS_SERVICE edge metadata so federation can pattern-match it
		// against the owning repo's parameterized endpoints.
		if pathLooksDynamic(p.Path) {
			ek := p.FromNodeKey + "->" + p.ToNodeKey + ":CALLS_SERVICE"
			m := p.Method
			if m == "" {
				m = "GET"
			}
			dynamicByEdge[ek] = append(dynamicByEdge[ek], map[string]string{
				"method": strings.ToUpper(m), "path": p.Path,
			})
			continue
		}
		method := p.Method
		if method == "" {
			method = "GET"
		}
		if g.exposedByHost(domainKey, method, p.Path, p.HostName) {
			// The call is addressed to a service of this domain (the host names the
			// service that exposes the endpoint): the call lands on that endpoint
			// (it is linked there, or reconciled later), it is no reference to
			// somebody else's.
			continue
		}
		epKey, epName := referenceKey(domainKey, method, p.RefPath, p.Addressee)
		g.touchEndpoint(epKey)
		epID, err := g.store.GetNodeIDByKey(epKey)
		if err == nil {
			// The path is also something THIS domain exposes: the call's host is
			// another service's, so the local endpoint is not its target.
			// A boundary endpoint that was retired when its last call went
			// (stale) is none of that: the call written back states it again.
			if n, nerr := g.store.GetNodeByID(epID); nerr == nil && n.Status == "stale" {
				err = store.ErrNotFound
			} else if nerr == nil && n.Status != "external" {
				continue
			}
		}
		if err != nil {
			epID, err = g.store.UpsertNode(store.NodeRow{
				NodeKey: epKey, Layer: "contract", NodeType: "endpoint",
				DomainKey: domainKey, Name: epName, Status: "external",
				FirstSeenRevisionID: revisionID, LastSeenRevisionID: revisionID,
				Confidence: 0.8, Freshness: 1.0, TrustScore: 0.8, Metadata: referenceMetadata(p.Addressee),
			})
			if err != nil {
				continue
			}
		} else {
			g.noteAddressee(epKey, p.Addressee)
		}
		edgeKey := p.FromNodeKey + "->" + epKey + ":CALLS_ENDPOINT"
		_, _ = g.store.UpsertEdge(store.EdgeRow{
			EdgeKey: edgeKey, FromNodeID: p.FromNodeID, ToNodeID: epID,
			FromNodeKey: p.FromNodeKey, ToNodeKey: epKey,
			EdgeType: "CALLS_ENDPOINT", DerivationKind: "linked", Active: true,
			LastSeenRevisionID: revisionID, Confidence: 0.80, Freshness: 1.0, TrustScore: 0.80,
			Metadata: "{}", ValidFromRevisionID: 0,
		})
		// The row is anchored at the file that makes the call, like the
		// CALLS_SERVICE row of the same fact: a re-read of the file marks it
		// stale, this pass states it again while the call is there, and the
		// retire step withdraws the edge when it is not. Stated as a new claim:
		// what a verifier said of the row before the file changed is not said
		// of this one.
		// The row is the call's own: the call text at the call line with the
		// record of the call, the one the arrow to the host carries.
		if _, err := g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
			TargetKind: "edge", SourceKind: "file", FilePath: p.File,
			LineStart: p.Line, LineEnd: p.Line,
			ExtractorID: p.ExtractorID, ExtractorVersion: "1.0",
			Confidence: 0.80, RevisionID: revisionID,
			AssertionKind: "text_contains", Assertion: p.Assertion,
		}); err != nil {
			return err
		}
	}
	for edgeKey, calls := range dynamicByEdge {
		edge, err := g.store.GetEdgeByKey(edgeKey)
		if err != nil {
			continue
		}
		meta := map[string]any{}
		_ = json.Unmarshal([]byte(edge.Metadata), &meta)
		meta["unmatched_calls"] = calls
		buf, err := json.Marshal(meta)
		if err != nil {
			continue
		}
		if err := g.store.UpdateEdgeMetadata(edge.EdgeID, string(buf)); err != nil {
			return err
		}
	}
	g.pendingExtEndpoints = nil
	return nil
}

// touchEndpoint remembers that this batch created or referenced an endpoint
// node, so reconcileEndpointLocality looks at those and not at the whole graph.
func (g *Graph) touchEndpoint(nodeKey string) {
	if !strings.HasPrefix(nodeKey, "contract:endpoint:") {
		return
	}
	if g.touchedEndpoints == nil {
		g.touchedEndpoints = map[string]bool{}
	}
	g.touchedEndpoints[nodeKey] = true
}

// exposedByHost says the endpoint a path names is exposed under the host's
// name: an endpoint node of the domain, not a reference, with an owner (a
// controller, a route table) whose key carries the host (endpointHasOwner).
func (g *Graph) exposedByHost(domainKey, method, path, host string) bool {
	if strings.TrimSpace(host) == "" {
		return false
	}
	key, _ := normalizeEndpointKey(domainKey, method, path)
	n, err := g.store.GetNodeByKey(key)
	if err != nil || n == nil || n.Status == "external" || n.Status == "stale" || n.Status == "deleted" {
		return false
	}
	return g.endpointHasOwner(n.NodeID, host)
}

// referenceMetadata is the metadata of a reference node: who the calls to it
// are addressed to, as the code writes it. "{}" for a reference with no addressee.
func referenceMetadata(addressee string) string {
	if addressee == "" {
		return "{}"
	}
	b, _ := json.Marshal(map[string]string{"addressee": addressee})
	return string(b)
}

// noteAddressee writes the addressee into the metadata of an existing reference
// node, through the store method that journals (a node upsert); a node that
// already says it is not written again. Two addressees that share a key (they
// differ only in characters the key cannot hold) keep the first one written.
func (g *Graph) noteAddressee(nodeKey, addressee string) {
	if addressee == "" {
		return
	}
	n, err := g.store.GetNodeByKey(nodeKey)
	if err != nil || n == nil {
		return
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(n.Metadata), &meta)
	if _, has := meta["addressee"]; has {
		return
	}
	meta["addressee"] = addressee
	buf, err := json.Marshal(meta)
	if err != nil {
		return
	}
	n.Metadata = string(buf)
	n.ValidFromRevisionID = 0 // update in place, as every resolver write
	_, uerr := g.store.UpsertNode(*n)
	g.noteEvidenceErr(uerr)
}

// endpointHasOwnEvidence reports whether a valid evidence row on the endpoint
// node comes from anything but a call-site: the creation rows ensureNodeID and
// the external-endpoint post-pass write ("referenced_entity",
// "system_generated") only say "somebody pointed at this address". Any other
// assertion (an endpoint, route or openapi extraction, an import) means the
// domain declares the endpoint itself.
func (g *Graph) endpointHasOwnEvidence(nodeID int64) bool {
	rows, err := g.store.ListEvidenceByNode(nodeID)
	if err != nil {
		return true // cannot tell: do not demote on a read failure
	}
	for _, r := range rows {
		if r.EvidenceStatus != "valid" || r.EvidencePolarity == "negative" || !store.IsObservationRow(r) {
			continue
		}
		switch r.AssertionKind {
		case "referenced_entity", "system_generated":
		default:
			return true
		}
	}
	return false
}

// reconcileEndpointLocality settles whether an endpoint node is this domain's
// own contract. An endpoint something in the domain EXPOSES is local (active).
// One that is only ever reached as a call target is somebody else's route, so
// it is "external" -- a calls_endpoint fact must not turn a client's outbound
// call into a claim that the caller serves that route. "Only reached as a call
// target" means: an incoming CALLS_ENDPOINT, no EXPOSES_ENDPOINT, and no
// evidence beyond the call-site's own creation rows; an endpoint with endpoint,
// route or openapi evidence stays active. Order-independent: it runs after
// every fact of the batch, so a controller resolved after its caller still
// wins. Only endpoints this batch touched are examined.
func (g *Graph) reconcileEndpointLocality(domainKey string) {
	touched := g.touchedEndpoints
	g.touchedEndpoints = nil
	active := true
	for key := range touched {
		n, err := g.store.GetNodeByKey(key)
		if err != nil || n == nil || n.NodeType != "endpoint" || n.DomainKey != domainKey {
			continue
		}
		if n.Status != "active" && n.Status != "external" {
			continue
		}
		in, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: n.NodeID, Active: &active})
		if err != nil {
			continue
		}
		exposed, called := false, false
		for _, e := range in {
			switch e.EdgeType {
			case "EXPOSES_ENDPOINT":
				exposed = true
			case "CALLS_ENDPOINT":
				called = true
			}
		}
		switch {
		case n.Status == "active" && called && !exposed && !g.endpointHasOwnEvidence(n.NodeID):
			g.noteEvidenceErr(g.store.SetNodeStatus(n.NodeID, "external"))
		case n.Status == "external" && (exposed || g.endpointHasOwnEvidence(n.NodeID)):
			g.noteEvidenceErr(g.store.SetNodeStatus(n.NodeID, "active"))
		}
	}
}

// retireProviderTwin cleans up what older builds left behind for a call to a
// named service: a synthetic code:provider:<domain>:<name> node and a hard
// CALLS_SERVICE edge from the caller to it, minted when the service was not a
// node yet. The call now lands on the service/external_system node, so the
// caller's edge to the twin is a claim its file no longer makes; the twin node
// goes with it once nothing else (and no file) holds it.
func (g *Graph) retireProviderTwin(domainKey, fromNodeKey, name string) {
	twinKey := canonicalNodeKey("code:provider:" + domainKey + ":" + name)
	twin, err := g.store.GetNodeByKey(twinKey)
	if err != nil || twin == nil || twin.FilePath != "" || twin.Status == "deleted" {
		return
	}
	edge, err := g.store.GetEdgeByKey(fromNodeKey + "->" + twinKey + ":CALLS_SERVICE")
	if err != nil || edge == nil || !edge.Active {
		return // not this caller's twin: a real, if file-less, local provider
	}
	g.noteEvidenceErr(g.store.DeactivateEdge(edge.EdgeID, "superseded_by_service_target"))
	active := true
	for _, f := range []store.EdgeFilter{{ToNodeID: twin.NodeID, Active: &active}, {FromNodeID: twin.NodeID, Active: &active}} {
		if rest, err := g.store.ListEdges(f); err != nil || len(rest) > 0 {
			return
		}
	}
	g.noteEvidenceErr(g.store.SetNodeStatus(twin.NodeID, "deleted"))
}

// mergeBraceEndpointTwin folds the endpoint node an older build keyed with the
// brace spelling ("GET /orders/{id}", from an OpenAPI file) into the canonical
// colon node ("GET /orders/:id") the same route now keys to. A no-op unless the
// path has brace parameters and the old node exists, so graphs minted by this
// build never pay for it.
func (g *Graph) mergeBraceEndpointTwin(domainKey, method, path, canonKey string, canonID int64) {
	if canonID == 0 || !strings.Contains(path, "{") {
		return
	}
	if method == "" {
		method = "GET"
	}
	path = strings.TrimRight(path, "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	oldKey := "contract:endpoint:" + strings.ToLower(domainKey) + ":" + strings.ToLower(strings.ToUpper(method)+":"+path)
	if oldKey == canonKey {
		return
	}
	old, err := g.store.GetNodeByKey(oldKey)
	if err != nil || old == nil || old.Status == "deleted" {
		return
	}
	g.foldEndpointTwin(old, canonKey, canonID)
}

// foldEndpointTwin moves every edge of the twin (incoming and outgoing, active
// or not) onto the canonical node and deletes the twin. An edge whose
// re-keyed form already exists is a duplicate: an active one is deactivated,
// an inactive one stays on the twin.
//
// Node evidence and aliases are NOT moved: the store has no journaled method
// for re-owning them (only AddEvidence/AddAlias for new rows), and a raw
// rewrite would diverge journal replay. They stay on the deleted twin (its
// evidence is superseded by SetNodeStatus); the canonical node carries its own
// creation evidence from the resolve that produced it.
func (g *Graph) foldEndpointTwin(old *store.NodeRow, canonKey string, canonID int64) {
	move := func(f store.EdgeFilter, r func() store.EdgeRepoint) {
		edges, _ := g.store.ListEdges(f)
		for _, e := range edges {
			err := g.store.RepointEdge(e.EdgeID, r())
			if errors.Is(err, store.ErrEdgeKeyConflict) {
				if e.Active {
					g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "merged_endpoint_twin"))
				}
				continue
			}
			g.noteEvidenceErr(err)
		}
	}
	move(store.EdgeFilter{ToNodeID: old.NodeID}, func() store.EdgeRepoint {
		return store.EdgeRepoint{NewToNodeID: canonID, NewToNodeKey: canonKey}
	})
	move(store.EdgeFilter{FromNodeID: old.NodeID}, func() store.EdgeRepoint {
		return store.EdgeRepoint{NewFromNodeID: canonID, NewFromNodeKey: canonKey}
	})
	g.noteEvidenceErr(g.store.SetNodeStatus(old.NodeID, "deleted"))
}

// foldBraceEndpoints converges a graph that still holds brace-keyed endpoint
// nodes ("...:get:/orders/{id}") without re-extracting the file that minted
// them: each is folded into its canonical colon node, or re-keyed to it when
// no such node exists yet. One pass per resolve over the domain's endpoints.
func (g *Graph) foldBraceEndpoints(domainKey string, revisionID int64) {
	eps, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "endpoint"})
	if err != nil {
		return
	}
	for i := range eps {
		n := eps[i]
		if n.Status == "deleted" || !strings.Contains(n.NodeKey, "{") {
			continue
		}
		parts := strings.SplitN(n.NodeKey, ":", 4)
		if len(parts) != 4 {
			continue
		}
		qn := parts[3]
		sep := strings.Index(qn, ":")
		if sep <= 0 {
			continue
		}
		method, path := qn[:sep], qn[sep+1:]
		canonPath := validate.CanonicalRoutePath(path)
		if canonPath == path {
			continue
		}
		canonKey := canonicalNodeKey(strings.Join(parts[:3], ":") + ":" + method + ":" + canonPath)
		if canonKey == n.NodeKey {
			continue
		}
		if canon, err := g.store.GetNodeByKey(canonKey); err == nil && canon != nil && canon.Status != "deleted" {
			g.foldEndpointTwin(&n, canonKey, canon.NodeID)
			continue
		}
		if err := g.store.RekeyNode(n.NodeID, n.NodeKey, canonKey, n.FilePath, revisionID); err != nil {
			g.noteEvidenceErr(err)
			continue
		}
		if moved, err := g.store.GetNodeByKey(canonKey); err == nil && moved != nil {
			moved.Name = strings.ToUpper(method) + " " + canonPath
			_, uerr := g.store.UpsertNode(*moved)
			g.noteEvidenceErr(uerr)
		}
		g.detResetNameIndex()
	}
}

// pathLooksDynamic reports whether a URL path embeds a concrete value (an id, a
// UUID, a token) rather than being a static route: /orders/42, /users/abc-123.
// The rule is the one pathHasInstanceValue states (isInstanceSegment): a
// segment is an instance value when it IS a value. A version or a name that
// merely contains a digit (/api/v1/orders, /oauth2/token) is literal.
func pathLooksDynamic(path string) bool { return pathHasInstanceValue(path) }

// fixModuleEdges reclassifies edges for nodes that the agent explicitly typed as "module".
// Only touches nodes that are already code:module (agent set from_type="module").
// For those nodes, INJECTS/DEPENDS_ON → CONTAINS.
// Does NOT promote provider → module — that's the agent's job.
func (g *Graph) fixModuleEdges(domainKey string) {
	active := true
	allEdges, err := g.store.ListEdges(store.EdgeFilter{Active: &active})
	if err != nil {
		return
	}

	// Collect known module node keys
	moduleNodes := make(map[string]bool)
	nodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
	for _, n := range nodes {
		if n.NodeType == "module" {
			moduleNodes[n.NodeKey] = true
		}
	}

	// Reclassify edges FROM module nodes: INJECTS/DEPENDS_ON → CONTAINS
	for _, e := range allEdges {
		if !moduleNodes[e.FromNodeKey] {
			continue
		}
		if e.EdgeType == "INJECTS" || e.EdgeType == "DEPENDS_ON" {
			err := g.store.RepointEdge(e.EdgeID, store.EdgeRepoint{NewEdgeType: "CONTAINS"})
			if errors.Is(err, store.ErrEdgeKeyConflict) {
				continue // a CONTAINS edge for this pair already exists — keep behavior: leave this one as-is
			}
			g.noteEvidenceErr(err)
		}
	}
}

// detectContainsConflicts finds nodes with multiple CONTAINS parents.
// If a node has CONTAINS edges from both parent and provides facts,
// keep the highest-confidence edge and deactivate others.
// Log conflicts as discoveries for diagnostics.
func (g *Graph) detectContainsConflicts(domainKey string, revisionID int64) {
	active := true
	allEdges, _ := g.store.ListEdges(store.EdgeFilter{Active: &active})

	// Group CONTAINS edges by child (to_node_id)
	childParents := map[int64][]store.EdgeRow{}
	for _, e := range allEdges {
		if e.EdgeType != "CONTAINS" {
			continue
		}
		if e.FromNodeID == e.ToNodeID || e.FromNodeKey == e.ToNodeKey {
			// self-CONTAINS is corrupt input — deactivate immediately and never
			// let it compete with a real parent in tie-breaking
			g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "self_contains"))
			continue
		}
		childParents[e.ToNodeID] = append(childParents[e.ToNodeID], e)
	}

	for childID, parents := range childParents {
		if len(parents) <= 1 {
			continue
		}

		// Group by parent node — same parent = duplicate (merge), different parent = conflict
		byParent := map[int64][]store.EdgeRow{}
		for _, p := range parents {
			byParent[p.FromNodeID] = append(byParent[p.FromNodeID], p)
		}

		// Deduplicate: same parent, multiple edges → keep highest confidence, remove rest
		for _, edges := range byParent {
			if len(edges) <= 1 {
				continue
			}
			best := edges[0]
			for _, e := range edges[1:] {
				if e.Confidence > best.Confidence {
					best = e
				}
			}
			for _, e := range edges {
				if e.EdgeID == best.EdgeID {
					continue
				}
				// Silent dedup — same relationship; tombstone instead of physical
				// delete (spec §2.1: graph facts are never hard-deleted with the
				// journal on — replay would keep a row the live db lost).
				g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "duplicate_contains"))
			}
		}

		// True conflict: different parents for the same child
		if len(byParent) <= 1 {
			continue
		}

		// Keep the edge with highest confidence across all parents
		best := parents[0]
		for _, p := range parents[1:] {
			if p.Confidence > best.Confidence {
				best = p
			}
		}

		for _, p := range parents {
			if p.FromNodeID == best.FromNodeID {
				continue // keep all edges from the winning parent
			}
			g.noteEvidenceErr(g.store.DeactivateEdge(p.EdgeID, "contains_conflict"))

			child, _ := g.store.GetNodeByID(childID)
			childName := ""
			if child != nil {
				childName = child.Name
			}
			g.store.AddDiscovery(store.Discovery{
				DomainKey:   domainKey,
				Category:    "contains_conflict",
				Title:       fmt.Sprintf("Multiple CONTAINS parents for %s", childName),
				Description: fmt.Sprintf("node %q has conflicting parents; kept %s, deactivated %s", childName, best.EdgeKey, p.EdgeKey),
				Source:      "system",
				Confidence:  0.9,
			})
		}
	}
}

// detectContainsCycles finds and breaks cycles in the CONTAINS hierarchy.
// Uses DFS to detect back-edges; deactivates the cycle-closing edge and
// logs a discovery for diagnostics.
func (g *Graph) detectContainsCycles(domainKey string, revisionID int64) {
	active := true
	allEdges, _ := g.store.ListEdges(store.EdgeFilter{Active: &active})

	// Build adjacency: parent → children
	children := map[int64][]int64{}
	edgeByPair := map[[2]int64]store.EdgeRow{}
	for _, e := range allEdges {
		if e.EdgeType != "CONTAINS" {
			continue
		}
		children[e.FromNodeID] = append(children[e.FromNodeID], e.ToNodeID)
		edgeByPair[[2]int64{e.FromNodeID, e.ToNodeID}] = e
	}

	// DFS cycle detection
	visited := map[int64]bool{}
	inStack := map[int64]bool{}

	var dfs func(node int64)
	dfs = func(node int64) {
		visited[node] = true
		inStack[node] = true
		for _, child := range children[node] {
			if !visited[child] {
				dfs(child)
			} else if inStack[child] {
				// Cycle — deactivate this edge
				edge := edgeByPair[[2]int64{node, child}]
				g.noteEvidenceErr(g.store.DeactivateEdge(edge.EdgeID, "contains_cycle"))

				n1, _ := g.store.GetNodeByID(node)
				n2, _ := g.store.GetNodeByID(child)
				name1, name2 := "", ""
				if n1 != nil {
					name1 = n1.Name
				}
				if n2 != nil {
					name2 = n2.Name
				}
				g.store.AddDiscovery(store.Discovery{
					DomainKey:   domainKey,
					Category:    "contains_cycle",
					Title:       fmt.Sprintf("CONTAINS cycle: %s -> %s", name1, name2),
					Description: fmt.Sprintf("CONTAINS cycle detected: %s -> %s; edge deactivated", name1, name2),
					Source:      "system",
					Confidence:  0.9,
				})
			}
		}
		inStack[node] = false
	}

	// the walk starts from the lowest node id first: which edge of a cycle is cut must not depend on map order
	starts := make([]int64, 0, len(children))
	for nodeID := range children {
		starts = append(starts, nodeID)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	for _, nodeID := range starts {
		if !visited[nodeID] {
			dfs(nodeID)
		}
	}
}

// expandStructuredFacts turns the structured enrichment form
// {"candidate_decisions":[...], "additional_facts":[...]} into one array of
// facts. Anything else is returned trimmed and unchanged. CleanModelFacts uses
// the same step, so what is cleaned is what the resolver reads.
func expandStructuredFacts(raw string) string {
	raw = strings.TrimSpace(raw)

	// Handle structured enrichment output: {"candidate_decisions":[], "additional_facts":[]}
	if strings.HasPrefix(raw, "{") {
		var structured map[string]any
		if err := json.Unmarshal([]byte(raw), &structured); err == nil {
			var combined []map[string]any
			if decisions, ok := structured["candidate_decisions"].([]any); ok {
				for _, d := range decisions {
					if dm, ok := d.(map[string]any); ok {
						combined = append(combined, dm)
					}
				}
			}
			if additional, ok := structured["additional_facts"].([]any); ok {
				for _, a := range additional {
					if am, ok := a.(map[string]any); ok {
						combined = append(combined, am)
					}
				}
			}
			// Either list alone is the structured form too, even when empty.
			_, hasDecisions := structured["candidate_decisions"].([]any)
			_, hasAdditional := structured["additional_facts"].([]any)
			if len(combined) > 0 || hasDecisions || hasAdditional {
				out, _ := json.Marshal(combined)
				raw = string(out)
			}
		}
	}
	return raw
}

// normalizeFacts rewrites common LLM field name variations to canonical names.
// LLMs (especially cheap models) invent field names like "from", "module", "source",
// "specifier", "url", "path", "items", "queue", "event_type" instead of the canonical
// "to", "target", "symbols". This normalizes them before JSON unmarshal.
func normalizeFacts(raw string) string {
	raw = expandStructuredFacts(raw)
	var arr []map[string]any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return raw // not an array of objects, return as-is
	}

	for i, fact := range arr {
		// Unwrap candidate wrapper format: {"candidate_id":"...","decision":"accept","fact":{...}}
		// Agents sometimes submit the wrapper as a top-level fact instead of the inner fact.
		if _, hasCandidateID := fact["candidate_id"]; hasCandidateID {
			if inner, ok := fact["fact"].(map[string]any); ok {
				decision, _ := fact["decision"].(string)
				if decision == "reject" {
					arr[i] = nil
					continue
				}
				// Preserve candidate_id on the inner fact for voting
				inner["candidate_id"] = fact["candidate_id"]
				arr[i] = inner
				fact = inner
			}
		}

		if !normalizeFactAliases(fact) {
			arr[i] = nil
			continue
		}

		arr[i] = fact
	}

	// Remove nil entries
	var clean []map[string]any
	for _, f := range arr {
		if f != nil {
			clean = append(clean, f)
		}
	}

	out, err := json.Marshal(clean)
	if err != nil {
		return raw
	}
	return string(out)
}

// normalizeFactAliases is the resolver's alias resolution for one fact: it
// moves the value from the field names models invent into the field
// resolveOneFact reads for the kind, and rewrites alias kinds. It reports false
// for a kind the resolver discards. CleanModelFacts and the merge's factKey use
// the same step, so all three agree on what a fact is about.
func normalizeFactAliases(fact map[string]any) bool {
	kind, _ := fact["kind"].(string)

	// Normalize "to" field — the primary target/path
	if _, ok := fact["to"]; !ok {
		for _, alias := range []string{"from", "module", "source", "specifier"} {
			if v, ok := fact[alias]; ok {
				// "from" for import means the module path (import X from './path')
				if s, ok := v.(string); ok && (kind == "import" || kind == "dependency") {
					fact["to"] = s
					delete(fact, alias)
					break
				}
			}
		}
	}

	// A model or an enum IS its name, so that is where the target lives.
	// The structural extractor emits {"kind":"model","name":"User"}, which
	// is the natural shape for a declaration — and Fact has no name field,
	// so without this the target was empty and every prisma model in the
	// repo resolved to one nameless node.
	if kind == "model" || kind == "enum" {
		if _, ok := fact["to"]; !ok {
			if v, ok := fact["name"].(string); ok && strings.TrimSpace(v) != "" {
				fact["to"] = v
				delete(fact, "name")
			}
		}
	}

	// Normalize "target" field — URL or endpoint path
	if _, ok := fact["target"]; !ok {
		for _, alias := range []string{"url", "path", "endpoint"} {
			if v, ok := fact[alias]; ok {
				fact["target"] = v
				delete(fact, alias)
				break
			}
		}
	}

	// An endpoint's route is its target; a route written in "to" is the
	// stand-in resolveOneFact falls back to.
	if kind == "endpoint" {
		if t, _ := fact["target"].(string); t == "" {
			if v, ok := fact["to"].(string); ok && v != "" {
				fact["target"] = v
				delete(fact, "to")
			}
		}
	}

	// Normalize "to" for produces/consumes — topic/event/queue name
	if kind == "produces" || kind == "consumes" {
		if _, ok := fact["to"]; !ok {
			for _, alias := range []string{"queue", "event_type", "topic", "event", "channel"} {
				if v, ok := fact[alias]; ok {
					fact["to"] = v
					delete(fact, alias)
					break
				}
			}
		}
	}

	// Normalize "symbols" field — imported names
	if _, ok := fact["symbols"]; !ok {
		for _, alias := range []string{"items", "imported", "names"} {
			if v, ok := fact[alias]; ok {
				fact["symbols"] = v
				delete(fact, alias)
				break
			}
		}
		// Single imported name in "target" field (haiku puts symbol name there)
		if kind == "import" {
			if _, ok := fact["symbols"]; !ok {
				if t, ok := fact["target"].(string); ok && !strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "http") {
					fact["symbols"] = []string{t}
					delete(fact, "target")
				}
			}
		}
	}

	// Normalize "method" for produces/consumes (haiku puts it in various fields)
	if kind == "produces" || kind == "consumes" {
		if _, ok := fact["method"]; !ok {
			for _, alias := range []string{"handler_method", "handler", "method_name"} {
				if v, ok := fact[alias]; ok {
					fact["method"] = v
					delete(fact, alias)
					break
				}
			}
		}
	}

	// Normalize kind aliases
	canonKind := factKindAliases[kind]
	switch {
	case canonKind == "injects" && kind != "depends_on":
		// Normalize to "injects" — constructor DI
		fact["kind"] = "injects"
		if _, ok := fact["to"]; !ok {
			for _, alias := range []string{"injects", "injected_type", "target", "dependency"} {
				if v, ok := fact[alias]; ok {
					fact["to"] = v
					delete(fact, alias)
					break
				}
			}
		}
	case kind == "dependency":
		// Normalize "dependency" to "import" — agents confuse npm deps with
		// imports. EXCEPT: a manifest dependency fact (Task 4, SQ-Contract 2)
		// carries `section` (dependencies/optionalDependencies/peerDependencies/
		// devDependencies) — only package.json entries set it, per
		// fact_schema.md's "Manifest dependency" template — and MUST reach
		// resolveOneFact's own "dependency" case, which is what turns section
		// into dependency_source and resolves the workspace-owning service
		// node. Rewriting it to "import" here would silently route every
		// manifest dependency fact through plain import handling instead,
		// making the whole feature dead code.
		if _, hasSection := fact["section"]; !hasSection {
			fact["kind"] = "import"
		}
	case kind == "depends_on":
		// Normalize "depends_on" to "injects" — agents mean constructor injection
		fact["kind"] = "injects"
		if _, ok := fact["to"]; !ok {
			if v, ok := fact["from"]; ok {
				// depends_on often has "from" as the source, but we need "to" for the target
				fact["to"] = v
				delete(fact, "from")
			}
		}
	case canonKind == "calls_service":
		// Normalize to "calls_service"
		fact["kind"] = "calls_service"
		if _, ok := fact["to"]; !ok {
			if v, ok := fact["target"]; ok {
				fact["to"] = v
				delete(fact, "target")
			}
		}
	case canonKind == "uses_model":
		// Normalize to "uses_model"
		fact["kind"] = "uses_model"
		if _, ok := fact["to"]; !ok {
			if v, ok := fact["model"]; ok {
				fact["to"] = v
				delete(fact, "model")
			}
		}
	case droppedFactKinds[kind]:
		// Drop non-standard kinds that don't map to edges
		return false
	}
	return true
}

// factTargetField names the field resolveOneFact reads as the target of a
// fact of this kind (after normalizeFactAliases), and the other of "to" and
// "target" when the resolver does not read it for the kind ("" when it reads
// both: a field usage has its model in "target" and its field in "to").
func factTargetField(kind string) (field, unread string) {
	switch kind {
	case "endpoint", "http_call", "calls_endpoint":
		return "target", "to"
	case "field_usage":
		return "to", ""
	case "mount":
		// a mount names its path in "target" and the attached name in "to":
		// both are kept.
		return "target", ""
	}
	return "to", "target"
}

// factKindAliases maps the alias spellings the resolver accepts to the schema
// kind they stand for. CleanModelFacts keeps these facts: the resolver decides
// what they mean.
var factKindAliases = map[string]string{
	"dependency_injection": "injects", "constructor_injection": "injects", "di": "injects",
	"depends_on":   "injects",
	"service_call": "calls_service", "method_call": "calls_service", "member_call_service": "calls_service",
	"model_access": "uses_model", "uses_modal": "uses_model", "model_usage": "uses_model",
}

// droppedFactKinds are non-standard kinds the resolver discards.
var droppedFactKinds = map[string]bool{
	"module_controller": true, "module_provider": true, "class_definition": true, "class": true,
	"uses_interceptor": true, "component": true, "uses_component": true, "hook_export": true,
	"hoc_export": true, "config_export": true, "hybrid_auth": true, "guard_strategy": true,
	"note": true, "config": true,
}

// mergeVotedExtractions combines multiple LLM vote extractions into one per file.
// AST and single extractions pass through unchanged.
// LLM votes are grouped by file+vote_group, facts are voted on.
func mergeVotedExtractions(extractions []store.ExtractionRow) []store.ExtractionRow {
	// Separate vote rows from non-vote rows
	var result []store.ExtractionRow
	voteGroups := map[string][]store.ExtractionRow{} // key: file_path+vote_group

	for _, ext := range extractions {
		if ext.ExtractionRole == "llm_vote" && ext.VoteGroup != "" {
			key := ext.FilePath + "|" + ext.VoteGroup
			voteGroups[key] = append(voteGroups[key], ext)
		} else {
			result = append(result, ext)
		}
	}

	// Merge each vote group — iterate keys sorted: map order is random and
	// file processing order must be deterministic run-to-run.
	groupKeys := make([]string, 0, len(voteGroups))
	for k := range voteGroups {
		groupKeys = append(groupKeys, k)
	}
	sort.Strings(groupKeys)
	for _, k := range groupKeys {
		votes := voteGroups[k]
		if len(votes) == 0 {
			continue
		}
		merged := mergeVoteGroup(votes)
		result = append(result, merged)
	}

	return result
}

// isHardFact returns true for fact kinds that come from deterministic code evidence
// (syntax, decorators, schema definitions). These should be accepted even with 1 vote.
// Inferred/linked facts require majority.
func isHardFact(fact map[string]any) bool {
	kind, _ := fact["kind"].(string)
	switch kind {
	case "model", "enum", "model_relation", "model_field", "endpoint", "provides", "injects",
		"declares_service", "produces", "consumes", "decorator", "import", "parent":
		return true
	}
	// Candidate decisions that accepted a hard fact
	if decision, ok := fact["decision"].(string); ok && decision == "accept" {
		if inner, ok := fact["fact"].(map[string]any); ok {
			return isHardFact(inner)
		}
	}
	return false
}

// voteConfidence returns the confidence for a voted fact.
// Hard facts: accept even 1 vote (confidence scales with vote count).
// Inferred facts: require 2/3 majority, otherwise dropped (returns 0).
func voteConfidence(count, totalVotes int, sampleFact map[string]any) float64 {
	if isHardFact(sampleFact) {
		// Union strategy for hard facts — accept any vote
		switch {
		case count >= totalVotes:
			return 0.95
		case count*2 >= totalVotes:
			return 0.80
		default:
			return 0.60 // Single vote — lower confidence but still accepted
		}
	}
	// Majority strategy for inferred facts
	switch {
	case count >= totalVotes:
		return 0.85
	case count*3 >= totalVotes*2:
		return 0.70
	default:
		return 0 // Drop — not enough votes
	}
}

func mergeVoteGroup(votes []store.ExtractionRow) store.ExtractionRow {
	totalVotes := len(votes)

	// Primary: vote by candidate_id (stable AST anchor)
	// Secondary: vote by canonical fact key (fallback for free-form facts)
	candidateVotes := map[string][]map[string]any{} // candidate_id → list of fact objects
	freeformVotes := map[string][]map[string]any{}  // canonical_key → list of fact objects

	for _, v := range votes {
		normalized := normalizeFacts(v.FactsJSON)
		var facts []map[string]any
		if err := json.Unmarshal([]byte(normalized), &facts); err != nil {
			continue
		}
		seenCandidate := map[string]bool{}
		seenFreeform := map[string]bool{}
		for _, f := range facts {
			cid, _ := f["candidate_id"].(string)
			if cid != "" {
				// Candidate-based: group by candidate_id
				if !seenCandidate[cid] {
					seenCandidate[cid] = true
					candidateVotes[cid] = append(candidateVotes[cid], f)
				}
			} else {
				// Free-form: group by canonical key
				key := canonicalFactKey(f)
				if !seenFreeform[key] {
					seenFreeform[key] = true
					freeformVotes[key] = append(freeformVotes[key], f)
				}
			}
		}
	}

	// Build merged facts
	var mergedFacts []json.RawMessage

	// Merge candidate votes — union strategy:
	// Hard facts (model, endpoint, declares_service, etc.): accept even 1 vote
	// Inferred facts (calls_service, etc.): require 2/3 majority
	// Iterate map keys sorted — fact order inside a file must be deterministic
	// (the resolver creates nodes in fact order; a model_relation processed
	// before its enum definition materializes a phantom model node).
	for _, cid := range sortedMapKeys(candidateVotes) {
		factList := candidateVotes[cid]
		count := len(factList)
		confidence := voteConfidence(count, totalVotes, factList[0])
		if confidence == 0 {
			continue
		}
		// Use first vote's fact, inject confidence
		fact := factList[0]
		// Extract the inner fact if it has a "fact" wrapper from candidate response
		if inner, ok := fact["fact"].(map[string]any); ok {
			inner["confidence"] = confidence
			b, _ := json.Marshal(inner)
			mergedFacts = append(mergedFacts, b)
		} else {
			fact["confidence"] = confidence
			delete(fact, "candidate_id")
			delete(fact, "decision")
			b, _ := json.Marshal(fact)
			mergedFacts = append(mergedFacts, b)
		}
	}

	// Merge free-form votes (fallback) — same union strategy
	for _, key := range sortedMapKeys(freeformVotes) {
		factList := freeformVotes[key]
		count := len(factList)
		confidence := voteConfidence(count, totalVotes, factList[0])
		if confidence == 0 {
			continue
		}
		fact := factList[0]
		fact["confidence"] = confidence
		b, _ := json.Marshal(fact)
		mergedFacts = append(mergedFacts, b)
	}

	mergedJSON := "[]"
	if len(mergedFacts) > 0 {
		b, _ := json.Marshal(mergedFacts)
		mergedJSON = string(b)
	}

	merged := votes[0]
	merged.ExtractionRole = "llm_merged"
	merged.FactsJSON = mergedJSON
	merged.Status = "extracted"
	return merged
}

func sortedMapKeys(m map[string][]map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// canonicalFactKey produces a stable key for voting comparison.
// Normalizes kind prefixes and field positions to handle LLM format variance.
func canonicalFactKey(f map[string]any) string {
	kind, _ := f["kind"].(string)
	to, _ := f["to"].(string)
	from, _ := f["from"].(string)
	target, _ := f["target"].(string)
	method, _ := f["method"].(string)

	// Strip code:/contract:/data: prefixes from kind
	kind = strings.ToLower(kind)
	for _, prefix := range []string{"code:", "contract:", "data:", "service:"} {
		kind = strings.TrimPrefix(kind, prefix)
	}

	// Normalize field positions: some agents put module path in "target" instead of "to"
	to = strings.ToLower(to)
	target = strings.ToLower(target)
	method = strings.ToLower(method)
	from = strings.ToLower(from)

	// For imports: the module path might be in to, target, or from
	if kind == "import" {
		// Merge to+target — whichever has a path-like value
		if to == "" && target != "" {
			to = target
			target = ""
		}
		// Method might hold the symbol name, not a real method
		if method != "" && !strings.Contains(method, ".") && to == "" {
			// method is probably the module path
			to = method
			method = ""
		}
	}

	// For injects: to is the type name, might be in target
	if kind == "injects" || kind == "inject" {
		kind = "injects"
		if to == "" && target != "" {
			to = target
			target = ""
		}
	}

	// Strip node key prefixes from values (code:service:domain:Name → name)
	to = stripNodeKeyPrefix(to)
	from = stripNodeKeyPrefix(from)
	target = stripNodeKeyPrefix(target)

	to = strings.TrimRight(to, "/")
	target = strings.TrimRight(target, "/")

	// Field identity is model-scoped: Battle.id and Cat.id must not merge.
	if kind == "model_field" {
		return kind + "|" + from + "." + to + "|" + target + "|" + method
	}

	return kind + "|" + to + "|" + target + "|" + method
}

func stripNodeKeyPrefix(s string) string {
	// "code:service:tom-and-jerry:ArenaService" → "arenaservice"
	parts := strings.Split(s, ":")
	if len(parts) > 1 {
		return strings.ToLower(parts[len(parts)-1])
	}
	return s
}

func buildImportAssertion(fact Fact) map[string]any {
	a := map[string]any{"module": fact.To}
	if len(fact.Symbols) > 0 {
		a["symbols"] = fact.Symbols
	}
	return a
}

func inferNodeKeyFromFile(domain, filePath string) string {
	name := inferNameFromPath(filePath)
	return canonicalNodeKey("code:module:" + domain + ":" + name)
}

func inferNodeKeyFromImport(domain, module string) string {
	name := inferNameFromImport(module)
	return canonicalNodeKey("code:module:" + domain + ":" + name)
}

// typedNodeKey creates a node key using the type provided by Claude in the fact.
// Falls back to "provider" if empty (most files are services/helpers).
func typedNodeKey(domain, name, nodeType string) string {
	if nodeType == "" {
		nodeType = "provider"
	}
	return canonicalNodeKey("code:" + nodeType + ":" + domain + ":" + name)
}

func typedNodeKeyFromFile(domain, filePath, nodeType string) string {
	pathKey := inferPathKey(filePath)
	return typedNodeKey(domain, pathKey, nodeType)
}

func typedNodeKeyFromImport(domain, module, nodeType string) string {
	name := inferNameFromImport(module)
	return typedNodeKey(domain, name, nodeType)
}

func inferImportEdgeType(fromKey, toKey string) string {
	fromType := extractNodeType(fromKey)
	toType := extractNodeType(toKey)

	// Module importing controllers/providers → CONTAINS
	if fromType == "module" && (toType == "controller" || toType == "provider") {
		return "CONTAINS"
	}
	// Controller/provider importing a provider → INJECTS (DI)
	if (fromType == "controller" || fromType == "provider") && toType == "provider" {
		return "INJECTS"
	}
	return "DEPENDS_ON"
}

// retypeImportEdges restates the import edges of a node whose type has just
// changed. The type of an import edge is derived from the types of its ends
// (inferImportEdgeType), by whichever pass read the importing file at the
// time: the structural pass writes `billing -> orders : DEPENDS_ON` while
// orders is keyed as a controller, and the same import is INJECTS once a
// reading makes orders a provider. The row that backs the edge
// (assertion_kind import_specifier, anchored at the importing file) is only
// stated again when the importer is read again — under the new type, so the
// old edge was withdrawn by a rescan of a file whose imports had not changed.
//
// The edge moves with the node instead: each live import row is stated on the
// edge the two types now give, and an edge left with nothing but its import
// rows is deactivated. An edge something else also states (a constructor
// injection, a model's own fact) keeps its type and its rows.
func (g *Graph) retypeImportEdges(nodeID, revisionID int64) {
	on := true
	var edges []store.EdgeRow
	for _, f := range []store.EdgeFilter{{FromNodeID: nodeID, Active: &on}, {ToNodeID: nodeID, Active: &on}} {
		es, err := g.store.ListEdges(f)
		if err != nil {
			g.noteEvidenceErr(err)
			return
		}
		edges = append(edges, es...)
	}
	for _, e := range edges {
		switch e.EdgeType {
		case "CONTAINS", "INJECTS", "DEPENDS_ON":
		default:
			continue
		}
		want := inferImportEdgeType(e.FromNodeKey, e.ToNodeKey)
		if want == e.EdgeType || e.FromNodeID == e.ToNodeID {
			continue
		}
		rows, err := g.store.ListEvidenceByEdge(e.EdgeID)
		if err != nil {
			g.noteEvidenceErr(err)
			continue
		}
		var imports []store.EvidenceRow
		others := 0
		for _, r := range rows {
			if r.EvidenceStatus != "valid" && r.EvidenceStatus != "revalidated" {
				continue
			}
			switch {
			case r.AssertionKind == "import_specifier":
				imports = append(imports, r)
			case !store.IsSignalExtractor(r.ExtractorID) && store.IsObservationRow(r):
				others++
			}
		}
		if len(imports) == 0 {
			continue
		}
		newKey := e.FromNodeKey + "->" + e.ToNodeKey + ":" + want
		if cur, err := g.store.GetEdgeByKey(newKey); err != nil || !cur.Active {
			if _, err := g.store.UpsertEdge(store.EdgeRow{
				EdgeKey: newKey, FromNodeID: e.FromNodeID, ToNodeID: e.ToNodeID,
				FromNodeKey: e.FromNodeKey, ToNodeKey: e.ToNodeKey,
				EdgeType: want, DerivationKind: "hard", Active: true,
				LastSeenRevisionID: revisionID, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
				Metadata: "{}",
			}); err != nil {
				g.noteEvidenceErr(err)
				continue
			}
		}
		for _, r := range imports {
			id, err := g.AddEdgeEvidence(newKey, validate.EvidenceInput{
				TargetKind: "edge", SourceKind: r.SourceKind, RepoName: r.RepoName, FilePath: r.FilePath,
				ExtractorID: r.ExtractorID, ExtractorVersion: r.ExtractorVersion, ASTRule: r.ASTRule,
				Confidence: r.Confidence, RevisionID: revisionID, Metadata: r.Metadata,
				Assertion: r.Assertion, AssertionKind: r.AssertionKind, AssertionVersion: r.AssertionVersion,
			})
			if err != nil {
				g.noteEvidenceErr(err)
				continue
			}
			// A structural run that already read the importing file keeps
			// the row it stated; it is this one now.
			if g.det != nil && id > 0 && r.FilePath != "" {
				g.det.evidenceByFile[r.FilePath] = append(g.det.evidenceByFile[r.FilePath], id)
			}
		}
		if others == 0 {
			g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "import restated as "+want+": an end changed type"))
		}
	}
}

func extractNodeType(nodeKey string) string {
	// "code:controller:domain:name" → "controller"
	parts := strings.SplitN(nodeKey, ":", 4)
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

// inferPathKey derives a canonical key segment from a file path.
// Uses the relative path without extension to avoid collisions.
// e.g. "arena-api/src/arena/arena.service.ts" → "arena-api/src/arena/arena.service"
func inferPathKey(filePath string) string {
	p := filePath
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".go", ".py", ".json", ".yaml", ".yml", ".prisma", ".graphql", ".proto", ".csproj", ".cs", ".java", ".rb"} {
		p = strings.TrimSuffix(p, ext)
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	return p
}

func inferNameFromPath(filePath string) string {
	// Get filename without extension
	parts := strings.Split(filePath, "/")
	filename := parts[len(parts)-1]
	// Remove extensions
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx", ".go", ".py", ".json", ".yaml", ".yml", ".prisma", ".graphql", ".proto", ".csproj", ".cs", ".java", ".rb"} {
		filename = strings.TrimSuffix(filename, ext)
	}
	return filename
}

func inferNameFromImport(module string) string {
	// Package specifiers (SQ-Contract 1): identity is the package, not the
	// import path — "@scope/package/sub" and "bare-module/sub" both resolve
	// to the package root, scope kept verbatim.
	// "@scope/package" → "@scope/package"
	// "bare-module/sub" → "bare-module"
	if pkg, _ := ParsePackageSpecifier(module); pkg != "" {
		return pkg
	}
	// Relative specifiers are not packages — fall back to the last path
	// segment as a bare stem (used for symbol-map fallback lookups).
	// "./local" → "local"
	if strings.HasPrefix(module, "./") || strings.HasPrefix(module, "../") {
		parts := strings.Split(module, "/")
		return parts[len(parts)-1]
	}
	return module
}

// normalizePascalCase converts a class-style identifier to the dot-case stem
// inferNameFromPath produces for the file it lives in, so a name-based
// reference and a path-based one land on the same node.
//
//	"ArenaService"         → "arena.service"
//	"BattleResultProducer" → "battle.result.producer"
//	"HTTPClient"           → "http.client"    (an acronym run is one word)
//	"CONFIG_SERVICE"       → "config_service" (no camel boundary to split on)
//	"already.lower"        → "already.lower"
//
// It splits on real word boundaries only: lower→upper, digit→upper, and the
// last letter of an acronym run when an uppercase is followed by a lowercase.
// Splitting on EVERY uppercase (the previous rule) shredded SCREAMING_SNAKE
// identifiers one letter per word — "CONFIG_SERVICE" became
// "c.o.n.f.i.g_.s.e.r.v.i.c.e".
//
// This is a NAME-level normalizer: the "_" and "." it leaves in place become
// the canonical "-" when the key built from it passes through
// canonicalNodeKey.
func normalizePascalCase(name string) string {
	if name == "" {
		return name
	}
	// SCREAMING_SNAKE / SCREAMING: every rune is an uppercase boundary, so a
	// case-split would shred it. There is no camel boundary here — lowercase
	// it whole and keep the separators the author wrote.
	if isUpperSnake(name) {
		return strings.ToLower(name)
	}
	runes := []rune(name)
	isUpper := func(r rune) bool { return r >= 'A' && r <= 'Z' }
	isLower := func(r rune) bool { return r >= 'a' && r <= 'z' }
	isDigit := func(r rune) bool { return r >= '0' && r <= '9' }

	var parts []string
	current := make([]rune, 0, len(runes))
	for i, r := range runes {
		if i > 0 && isUpper(r) && len(current) > 0 {
			prev := runes[i-1]
			nextIsLower := i+1 < len(runes) && isLower(runes[i+1])
			// "arenaService" / "v2Service" → boundary before the upper.
			// "HTTPClient" → boundary at the C, the last upper before a lower.
			if isLower(prev) || isDigit(prev) || (isUpper(prev) && nextIsLower) {
				parts = append(parts, strings.ToLower(string(current)))
				current = current[:0]
			}
		}
		current = append(current, r)
	}
	if len(current) > 0 {
		parts = append(parts, strings.ToLower(string(current)))
	}
	return strings.Join(parts, ".")
}

// isUpperSnake reports whether name carries no case information at all —
// only uppercase letters, digits and separators (SESSION_COOKIE, ORDERS, V2).
func isUpperSnake(name string) bool {
	hasLetter := false
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return hasLetter
}

// canonicalNodeKey returns key in the one spelling the whole system agrees on
// (SQ-Contract 3, documented in validate.NormalizeNodeKey). Every key the
// resolver mints OR looks up goes through here, so a key minted from a class
// name and one minted from a file path are the same string, and an edge key
// built from these strings names nodes that actually exist.
//
// A key that does not parse as layer:type:domain:qualified_name is returned
// unchanged — the caller is building a prefix or a partial, and the existing
// behaviour stands.
func canonicalNodeKey(key string) string {
	if norm, err := validate.NormalizeNodeKey(key); err == nil {
		return norm
	}
	return key
}

// CanonicalNodeKey exposes canonicalNodeKey to writers outside this package
// (the MCP save_manifest handler mints infra nodes of its own). One rule, one
// implementation: a caller that re-derives it becomes a second spelling.
func CanonicalNodeKey(key string) string { return canonicalNodeKey(key) }

// flattenName strips dots, dashes, underscores, slashes and lowercases for fuzzy comparison.
func flattenName(name string) string {
	r := strings.NewReplacer(".", "", "-", "", "_", "", "/", "", "\\", "", " ", "")
	return strings.ToLower(r.Replace(name))
}

type scanFileIndex struct {
	byClassName map[string]string // PascalCase class name → file_path
	byStem      map[string]string // normalized file stem → file_path
	byPath      map[string]string // file_path → type of the file's node (fileNodeType); "" = the reading says nothing
	typeStated  map[string]bool   // file_path → the reading states a type for the file itself
	stated      map[string]string // file_path → the type the reading states (fileStatedType); "" = none
}

// buildScanFileIndex indexes the readings a resolve works from. The type it
// holds for a file is fileNodeType of that file's reading — derived here, from
// the row's from_type and facts, by the function the per-file loop uses.
func (g *Graph) buildScanFileIndex(extractions []store.ExtractionRow) scanFileIndex {
	idx := scanFileIndex{
		byClassName: make(map[string]string),
		byStem:      make(map[string]string),
		byPath:      make(map[string]string),
		typeStated:  make(map[string]bool),
		stated:      make(map[string]string),
	}
	for _, ext := range extractions {
		if ext.FilePath == "" {
			continue
		}
		var facts []Fact
		if ext.FromType == "" && ext.FactsJSON != "" {
			// Unparseable facts are no facts: the per-file loop skips such a row.
			_ = json.Unmarshal([]byte(normalizeFacts(ext.FactsJSON)), &facts)
		}
		idx.byPath[ext.FilePath] = g.fileNodeType(ext.FromType, facts)
		idx.typeStated[ext.FilePath] = ext.FromType != ""
		idx.stated[ext.FilePath] = g.fileStatedType(ext.FromType, facts)
		stem := inferNameFromPath(ext.FilePath)
		idx.byStem[strings.ToLower(stem)] = ext.FilePath
		idx.byStem[flattenName(stem)] = ext.FilePath
		if pc := pascalCaseFromFileStem(stem); pc != "" {
			idx.byClassName[pc] = ext.FilePath
		}
	}
	return idx
}

func pascalCaseFromFileStem(stem string) string {
	if stem == "" {
		return ""
	}
	var parts []string
	for _, seg := range strings.Split(stem, ".") {
		for _, sub := range strings.Split(seg, "-") {
			if sub == "" {
				continue
			}
			parts = append(parts, strings.ToUpper(sub[:1])+sub[1:])
		}
	}
	return strings.Join(parts, "")
}

func isPlausibleClassName(name string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	if strings.Contains(name, "<") || strings.Contains(name, ">") {
		return false
	}
	if strings.HasPrefix(lower, "i.") || strings.HasPrefix(lower, "i_") {
		return false
	}
	if strings.Contains(lower, "service.scope") || strings.Contains(lower, "hub.context") {
		return false
	}
	return true
}

func inferNodeTypeFromClassName(className string) string {
	// Only @Controller (REST) defines controllers. @WebSocketGateway → provider.
	if strings.HasSuffix(className, "Controller") {
		return "controller"
	}
	// SignalR hubs are WS controllers (dotnet pack: Hub subclass = controller surface).
	if strings.HasSuffix(className, "Hub") {
		return "controller"
	}
	return "provider"
}

func (g *Graph) registerClassNameAliases(nodeID int64, fileStem string) {
	if pc := pascalCaseFromFileStem(fileStem); pc != "" {
		g.registerNodeAlias(nodeID, pc, "class_name")
	}
}

// buildFileImportMap builds a symbol → resolved file path map from the import facts of a file.
// The resolved path is the module file's directory joined with the relative import specifier
// as written, e.g.:
//
//	moduleFile: "svc-a/src/tom/tom.module.ts"
//	import symbols=["TomController"] to="./tom.controller"
//	→ "TomController" → "svc-a/src/tom/tom.controller"
//
// Only relative imports (starting with "./" or "../") are indexed; package imports are skipped.
func buildFileImportMap(moduleFilePath string, facts []Fact) map[string]string {
	m := make(map[string]string)
	moduleDir := filepath.Dir(moduleFilePath)
	for _, f := range facts {
		if f.Kind != "import" {
			continue
		}
		if !strings.HasPrefix(f.To, "./") && !strings.HasPrefix(f.To, "../") {
			continue
		}
		// Resolve the relative path from the module file's directory.
		resolved := filepath.Join(moduleDir, f.To)
		// Normalize path separators.
		resolved = strings.ReplaceAll(resolved, "\\", "/")
		// Index each symbol imported from this path.
		for _, sym := range f.Symbols {
			if sym != "" {
				m[sym] = resolved
			}
		}
		// Also index the bare stem as a fallback (e.g. if symbols list is empty).
		stem := inferNameFromImport(f.To)
		if stem != "" && len(f.Symbols) == 0 {
			m[stem] = resolved
		}
	}
	return m
}

// resolveViaImportMapThenClassName resolves a provides/parent target symbol to a node.
// Strategy:
//  1. Import-map lookup: if the symbol appears in the module file's import declarations,
//     use the resolved file path to find the exact node (path-keyed, domain-scoped).
//     This is O(1) and immune to same-class-name collisions across services.
//  2. Fall back to class-name / scan-index resolution (resolveClassNameTarget).
func (g *Graph) resolveViaImportMapThenClassName(domainKey string, revisionID int64, symbol string, importMap map[string]string) (string, int64) {
	if importMap != nil {
		if resolvedPath, ok := importMap[symbol]; ok {
			// The node of the file the specifier names, whatever its type
			// (file_node.go); the class name suggests one only as a last resort.
			keyPath, targetFile := g.importReferencePath(domainKey, resolvedPath)
			nodeKey := canonicalNodeKey(g.fileKey(domainKey, keyPath, inferNodeTypeFromClassName(symbol)))
			// Try to get existing node first.
			if n, err := g.store.GetNodeByKey(nodeKey); err == nil && n.Status != "deleted" {
				return nodeKey, n.NodeID
			}
			// Node may not exist yet if this file hasn't been processed; ensure
			// it, under the real file when the graph knows which one it is.
			id := g.ensureNodeID(domainKey, revisionID, nodeKey, inferNameFromPath(resolvedPath), targetFile)
			if id != 0 {
				return nodeKey, id
			}
		}
	}
	// Fall back to existing class-name / scan-index resolution.
	return g.resolveClassNameTarget(domainKey, revisionID, symbol)
}

func (g *Graph) resolveClassNameTarget(domainKey string, revisionID int64, className string) (string, int64) {
	if !isPlausibleClassName(className) {
		return "", 0
	}

	// Generic wrapper (C#): "IHubContext<ScoreHub>" — the type argument is the
	// real application target; the wrapper is framework plumbing.
	if i := strings.Index(className, "<"); i > 0 && strings.HasSuffix(className, ">") {
		inner := strings.TrimSpace(className[i+1 : len(className)-1])
		if key, id := g.resolveClassNameTarget(domainKey, revisionID, inner); id != 0 {
			return key, id
		}
		className = className[:i]
	}

	// C# interface convention: "IScoreService" resolves to its implementation
	// "ScoreService" when that class is a known node. Only applies when the
	// stripped name resolves — otherwise the interface name is kept as-is.
	if len(className) >= 3 && className[0] == 'I' &&
		className[1] >= 'A' && className[1] <= 'Z' &&
		className[2] >= 'a' && className[2] <= 'z' {
		if key, id := g.lookupClassNameTarget(domainKey, revisionID, className[1:]); id != 0 {
			return key, id
		}
	}

	if key, id := g.lookupClassNameTarget(domainKey, revisionID, className); id != 0 {
		return key, id
	}

	// Deterministic mode stops here. Everything below MINTS a node out of a
	// name — the one thing "no edge without a unique target" exists to refuse —
	// and the caller turns a zero into a recorded refusal instead.
	if g.detOn() {
		return "", 0
	}

	// Last resort: create stem-based provider (may merge when file is processed later).
	// Package specifiers (SQ-Contract 1): an injects/provides target that is
	// itself a package specifier (e.g. "@okeep/ui/button") must land on the
	// package node, not a per-subpath node — route through the same parser
	// the import handler uses so both fact kinds agree on one node per
	// package. Ordinary class names ("ArenaService") have no "/" and no "@"
	// prefix, so ParsePackageSpecifier returns them unchanged and this is a
	// no-op for the common case.
	identity := className
	if pkg, _ := ParsePackageSpecifier(className); pkg != "" {
		identity = pkg
		// "@scope/pkg" and "pkg/sub" are npm specifiers by shape — but only
		// in a file whose imports name npm packages, and only when the name
		// is not a path ("src/user/user.service", "./x", "orders/OrderService"
		// from a .py or .cs file are class or path names, not packages).
		if isNpmPackageSpecifier(importEcosystemOfFile(g.currentFilePath), className, pkg) {
			key := packageNodeKey(domainKey, "npm", deps.Normalize("npm", pkg))
			return key, g.ensureNodeID(domainKey, revisionID, key, pkg, "")
		}
	}
	dotCase := normalizePascalCase(identity)
	nodeType := inferNodeTypeFromClassName(className)
	key := typedNodeKey(domainKey, dotCase, nodeType)
	id := g.ensureNodeID(domainKey, revisionID, key, dotCase, "")
	return key, id
}

// deriveServiceContains adds deterministic service→code CONTAINS edges from path
// ownership: a code node whose file lives under a service's root directory (the
// dir of its .csproj) and has no CONTAINS parent belongs to that service.
// The pass owns the row it writes (anchored at the code file, so it goes stale
// when the file is read again) and states it again on every resolve for as
// long as the node is there and has no other parent.
// Restricted to module-less stacks (C# files) — in NestJS the @Module is the
// container and service→module containment is intentionally not modeled.
func (g *Graph) deriveServiceContains(domainKey string, revisionID int64) error {
	services, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "service"})
	type svcRoot struct {
		key  string
		id   int64
		root string
	}
	var roots []svcRoot
	for _, s := range services {
		if s.Status != "active" || s.FilePath == "" {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(s.FilePath))
		root := dir + "/"
		if dir == "." {
			// csproj at the repo root (standalone repo scan): the service
			// owns every parentless code file — "./" would match nothing.
			root = ""
		}
		roots = append(roots, svcRoot{s.NodeKey, s.NodeID, root})
	}
	if len(roots) == 0 {
		return nil
	}
	sort.Slice(roots, func(i, j int) bool { return len(roots[i].root) > len(roots[j].root) })

	// parents: the active CONTAINS parents of a node, by key.
	containsEdges, _ := g.store.ListEdges(store.EdgeFilter{EdgeType: "CONTAINS"})
	parents := map[string]map[string]int64{}
	for _, e := range containsEdges {
		if e.Active {
			if parents[e.ToNodeKey] == nil {
				parents[e.ToNodeKey] = map[string]int64{}
			}
			parents[e.ToNodeKey][e.FromNodeKey] = e.EdgeID
		}
	}

	nodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey})
	for _, n := range nodes {
		if n.Status != "active" || n.FilePath == "" || !strings.HasPrefix(n.NodeKey, "code:") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(n.FilePath), ".cs") {
			continue
		}
		// Only a node that is there in its own right is contained. A file
		// whose re-read no longer states the node leaves the node's creation
		// row lapsed; this edge must not be what keeps such a node, written
		// anew or stated again.
		if g.ownCreationRowLapsed(n.NodeID, n.FilePath) {
			continue
		}
		for _, r := range roots {
			if !strings.HasPrefix(filepath.ToSlash(n.FilePath), r.root) {
				continue
			}
			// A parent that is not this service (a module, another service)
			// is the container. The edge this pass derived earlier is not
			// "a parent" that excuses the pass: it is this pass's own
			// statement, and when the file was read again its row went stale
			// with the file's other rows — the pass states it again, or the
			// retire step after resolve withdraws the edge although the node
			// is still there. A row that is still live is left alone.
			if ps := parents[n.NodeKey]; len(ps) > 0 {
				own, mine := ps[r.key]
				if !mine || len(ps) > 1 || g.edgeHasLiveEvidence(own) {
					break
				}
			}
			edgeKey := r.key + "->" + n.NodeKey + ":CONTAINS"
			_, _ = g.store.UpsertEdge(store.EdgeRow{
				EdgeKey: edgeKey, FromNodeID: r.id, ToNodeID: n.NodeID,
				FromNodeKey: r.key, ToNodeKey: n.NodeKey,
				EdgeType: "CONTAINS", DerivationKind: "inferred", Active: true,
				LastSeenRevisionID: revisionID, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
				Metadata: "{}", ValidFromRevisionID: 0,
			})
			if err := g.addEdgeCreationEvidenceAs(edgeKey, revisionID, n.FilePath,
				"chronicle:resolve:service_containment", "system_generated", "",
				"unverified", "derived from path ownership"); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// restateFileNodes states again the creation row of every node whose file this
// resolve holds a reading of that says what the file is (a from_type). The row
// is anchored at the file and went stale when the file was read again; a
// reading with facts states it through ensureNodeID, a reading that gives the
// type and no facts (a class other files only name) has no fact to do it. A
// reading that says nothing of the file (no type) leaves the row lapsed, and
// the retire step then decides about the node. Model path only: deterministic
// mode keeps its rows by its own replacement contract.
func (g *Graph) restateFileNodes(domainKey string, revisionID int64) {
	if g.det != nil {
		return
	}
	paths := make([]string, 0, len(g.scanFileIndex.byPath))
	for path, stated := range g.scanFileIndex.typeStated {
		if stated {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		key := canonicalNodeKey(g.fileKey(domainKey, path, g.scanFileIndex.byPath[path]))
		id, err := g.store.GetNodeIDByKey(key)
		if err != nil || g.foldedFileNode(key, path) != nil {
			// The reading states a type the file's node does not have yet, and
			// has no fact that would ask for the node: it moves here.
			if n := g.codeNodeOfFile(domainKey, path); n != nil && n.FilePath != "" {
				if id = g.ensureNodeID(domainKey, revisionID, key, inferNameFromPath(path), path); id != 0 {
					err = nil
				}
			}
		}
		if err != nil || !g.ownCreationRowLapsed(id, path) {
			continue
		}
		g.noteEvidenceErr(g.addCreationEvidenceAs(key, revisionID, inferNameFromPath(path), path,
			"chronicle:resolve:ensure_node", "referenced_entity",
			"unverified", "stated by the reading of the file"))
	}
}

// ownCreationRowLapsed reports whether the node's creation row at its own file
// exists and is not live (stale, superseded, invalidated).
func (g *Graph) ownCreationRowLapsed(nodeID int64, filePath string) bool {
	evs, err := g.store.ListEvidenceByNode(nodeID)
	if err != nil {
		return false
	}
	for _, ev := range evs {
		if ev.ExtractorID == "chronicle:resolve:ensure_node" && ev.FilePath == filePath && ev.EvidencePolarity != "negative" {
			return ev.EvidenceStatus != "valid" && ev.EvidenceStatus != "revalidated"
		}
	}
	return false
}

// edgeHasLiveEvidence reports whether a positive row of the edge is valid.
func (g *Graph) edgeHasLiveEvidence(edgeID int64) bool {
	evs, err := g.store.ListEvidenceByEdge(edgeID)
	if err != nil {
		return true // unknown: do not rewrite
	}
	for _, ev := range evs {
		if (ev.EvidenceStatus == "valid" || ev.EvidenceStatus == "revalidated") && ev.EvidencePolarity != "negative" && store.IsObservationRow(ev) {
			return true
		}
	}
	return false
}

// lookupClassNameTarget resolves a class name to an existing (or scanned-file-backed)
// node without ever creating a phantom stem-based node. Returns ("", 0) when the
// name doesn't resolve.
func (g *Graph) lookupClassNameTarget(domainKey string, revisionID int64, className string) (string, int64) {
	// Scanned file index — covers zero-fact files referenced by module provides/injects.
	if fp := g.scanFileIndex.byClassName[className]; fp != "" {
		nodeKey := g.fileKey(domainKey, fp, inferNodeTypeFromClassName(className))
		id := g.ensureNodeID(domainKey, revisionID, nodeKey, inferNameFromPath(fp), fp)
		return nodeKey, id
	}

	dotCase := normalizePascalCase(className)
	flat := flattenName(className)

	if aliasNodes, err := g.store.FindCodeNodesByAlias(domainKey, className, ""); err == nil && len(aliasNodes) == 1 {
		return aliasNodes[0].NodeKey, aliasNodes[0].NodeID
	}
	if aliasNodes, err := g.store.FindCodeNodesByAlias(domainKey, dotCase, ""); err == nil && len(aliasNodes) == 1 {
		return aliasNodes[0].NodeKey, aliasNodes[0].NodeID
	}

	// Path-keyed nodes (canonical): match by flattened name on existing nodes.
	for _, nodeType := range []string{"provider", "controller", "module"} {
		nodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: nodeType})
		for _, n := range nodes {
			if n.Status == "deleted" {
				continue
			}
			if flattenName(n.Name) == flat {
				return n.NodeKey, n.NodeID
			}
			keyParts := strings.Split(n.NodeKey, ":")
			if len(keyParts) > 0 {
				lastPart := keyParts[len(keyParts)-1]
				if flattenName(filepath.Base(lastPart)) == flat || flattenName(lastPart) == flat {
					return n.NodeKey, n.NodeID
				}
			}
		}
	}

	// Legacy stem-keyed nodes (pre-path merge).
	prefix := "code:provider:" + domainKey + ":"
	candidates := []string{
		strings.ToLower(dotCase),
		strings.ReplaceAll(strings.ToLower(dotCase), ".", "-"),
		strings.ToLower(className),
		flat,
	}
	for _, c := range candidates {
		key := canonicalNodeKey(prefix + c)
		if n := g.fileReferenceNode(key, ""); n != nil {
			return n.NodeKey, n.NodeID
		}
		key = canonicalNodeKey("code:controller:" + domainKey + ":" + c)
		if n := g.fileReferenceNode(key, ""); n != nil {
			return n.NodeKey, n.NodeID
		}
	}

	// Stem from scan index without exact PascalCase hit.
	if fp := g.scanFileIndex.byStem[strings.ToLower(dotCase)]; fp != "" {
		nodeKey := g.fileKey(domainKey, fp, inferNodeTypeFromClassName(className))
		id := g.ensureNodeID(domainKey, revisionID, nodeKey, inferNameFromPath(fp), fp)
		return nodeKey, id
	}

	return "", 0
}

// resolveInjectTarget is kept for callers outside resolveOneFact.
func (g *Graph) resolveInjectTarget(domainKey string, revisionID int64, className string, _ string) (string, int64) {
	return g.resolveClassNameTarget(domainKey, revisionID, className)
}

// SaveFileExtraction stores extraction results from a scan agent. The reading
// is tied to the blob of the file on disk now (see SaveExtractionAt); a file
// that cannot be read is stored with "" (unknown).
func (g *Graph) SaveFileExtraction(revisionID int64, domain, filePath, status, fromType, factsJSON, errorMsg string) (int64, error) {
	return g.SaveFileExtractionWithVote(revisionID, domain, filePath, status, fromType, factsJSON, errorMsg, "single", "", 0)
}

func (g *Graph) SaveFileExtractionWithVote(revisionID int64, domain, filePath, status, fromType, factsJSON, errorMsg, role, voteGroup string, voteIndex int) (int64, error) {
	blob, _ := gitutil.FileBlobSHA(ProjectRoot(), filePath)
	id, _, err := g.store.SaveExtractionAt(revisionID, domain, filePath, blob, status, fromType, factsJSON, errorMsg, role, voteGroup, voteIndex)
	return id, err
}

// fileNodeType is the type of the node a file's reading describes — the one
// answer for every reader: the scan file index (a reference to the file from
// anywhere, by class name, stem or path) and the per-file loop (the file's own
// facts). The file-level from_type, else the first type one of its facts
// states, else the default for a file that has facts (fileNodeTypeFromFacts);
// then through the registry (NormalizeNodeType), so a model's "service" is the
// provider it meant. Two readers deriving it separately is how one file was
// asked for under two keys and its node re-keyed back and forth.
//
// "" means the reading says nothing about the file: no type and no facts.
// Nothing keys a node of its own from such a reading; a reference by name may
// still infer a type from the name.
func (g *Graph) fileNodeType(fromType string, facts []Fact) string {
	t := fromType
	if t == "" {
		if len(facts) == 0 {
			return ""
		}
		t = fileNodeTypeFromFacts(facts)
	}
	t, _ = NormalizeNodeType(g.reg, "code", t)
	return t
}

func fileNodeTypeFromFacts(facts []Fact) string {
	for _, f := range facts {
		if f.FromType != "" {
			return f.FromType
		}
	}
	// Default to "provider" — most files are services/helpers, not modules.
	// Modules (DI containers) are rare and agents should explicitly set from_type="module".
	return "provider"
}

// factKindOrder orders facts within one file: definitions → structure → references.
func factKindOrder(kind string) int {
	switch kind {
	case "declares_service", "model", "enum":
		return 0
	case "import", "provides", "endpoint":
		return 1
	case "model_relation", "parent":
		return 3
	default:
		return 2
	}
}

func fileTypeOrderFromFacts(facts []Fact) int {
	// Service-declaring files (package.json, .csproj) strictly first: parent
	// facts in code files reference the service node by name.
	for _, f := range facts {
		if f.Kind == "declares_service" {
			return 0
		}
	}
	for _, f := range facts {
		if f.Kind == "model" || f.Kind == "enum" {
			return 1 // schema files next — creates model nodes before references
		}
	}
	for _, f := range facts {
		if f.Kind == "endpoint" {
			return 1 // files that expose endpoints second
		}
	}
	for _, f := range facts {
		if f.Kind == "produces" || f.Kind == "consumes" {
			return 2 // async handlers third
		}
	}
	return 3 // everything else last
}

// cleanCallTarget normalizes an http_call target before host/path parsing.
// Extractors report what the code says, which is often not a plain URL:
// "process.env.TOM_API_URL + '/tom/status'", "`${base}/x`", quoted fragments.
// Strips quotes/backticks/spaces and concatenation operators so the remaining
// string parses like a URL again.
func cleanCallTarget(url string) string {
	r := strings.NewReplacer("'", "", "\"", "", "`", "", " +", "", "+ ", "", " ", "")
	return r.Replace(strings.TrimSpace(url))
}

func extractPathFromURL(url string) string {
	// "http://tom-api:3001/tom/status" → "/tom/status"
	// "http://api:3000/orders/stats?from=2024" → "/orders/stats"
	u := cleanCallTarget(url)
	path := ""
	if a := callAddressOf(url); a.env != "" || (a.scheme != "" && peerCallSchemes[a.scheme]) || (a.bad == "" && a.host != "" && !strings.ContainsAny(a.host, "${}()")) {
		// The parser read a host (or the one variable that stands for it):
		// the path is what follows it.
		path = a.path
	} else if idx := strings.Index(u, "/"); idx >= 0 {
		path = u[idx:]
	}
	if !strings.HasPrefix(path, "/") {
		return "" // "?q=1" after a host is a query, not a path
	}
	// Strip query string and fragment (an interpolated parameter `#{id}` or a `?` inside a
	// placeholder is neither)
	path = cutQueryFragment(path)
	// Strip trailing slash for consistent matching
	return strings.TrimRight(path, "/")
}

// looksURLShaped reports whether s carries any of the shape markers of a URL
// or path — a scheme, a slash, or a dot. FindUnmatchedHTTPCalls uses it to
// drop calls_service rows whose target is an unresolved service-locator
// string (e.g. "SupportOutbox") rather than an actual HTTP call: such a
// string has none of these markers, so it isn't URL-shaped at all.
func looksURLShaped(s string) bool {
	if s == "" {
		return false
	}
	return strings.Contains(s, "://") || strings.Contains(s, "/") || strings.Contains(s, ".")
}

// joinRoutePath joins a controller prefix and a route segment into a normalized path.
// Strips surrounding slashes from each part, then reassembles with a leading slash.
func joinRoutePath(prefix, route string) string {
	prefix = strings.Trim(prefix, "/")
	route = strings.Trim(route, "/")
	switch {
	case prefix == "" && route == "":
		return "/"
	case prefix == "":
		return "/" + route
	case route == "":
		return "/" + prefix
	default:
		return "/" + prefix + "/" + route
	}
}

// normalizeEndpointKey builds a consistent endpoint node key from method + path.
// Format: "contract:endpoint:{domain}:{method}:{path}" where path preserves slashes.
// This MUST be used by all code that creates or looks up endpoint nodes a
// repository exposes; a call's reference is keyed by referenceKey (the same
// shape, with the addressee after the method).
//
// The route shape is the one canonicalNodeKey preserves verbatim (SQ-Contract
// 3, rule 1): "[invoiceId]" lowercases to "[invoiceid]" and keeps its brackets
// as one path segment, so a reference normalized on the import_all side lands
// on this very key.
func normalizeEndpointKey(domainKey, method, path string) (nodeKey string, displayName string) {
	return referenceKey(domainKey, method, path, "")
}

// referenceKey is THE function that builds the key of an endpoint node: of an
// endpoint the repository exposes (no addressee) and of the reference a call
// makes to somebody else's endpoint (W13b, address contract Amendment 1).
//
// Form: contract:endpoint:<domain>:<method>[-<addressee>]:<path>
//
// The addressee is who the call is addressed to as the code writes it (the
// literal host without port, else the name its base address is read from); it
// goes into the key after the method, lower-case, a character the key cannot
// hold ([a-z0-9_-] are the ones the route shape of a key keeps) as "-". So
// `GET ${ORDERS_URL}/health` and `GET ${STOCK_URL}/health` are two nodes
// (get-orders_url, get-stock_url), and a reference never has the key of an
// endpoint the repository exposes, whatever the path: no method of an endpoint
// holds a "-". The node's name stays "METHOD /path"; the addressee as written
// is in the node's metadata (`addressee`).
func referenceKey(domainKey, method, path, addressee string) (nodeKey string, displayName string) {
	method = strings.ToUpper(method)
	if method == "" {
		method = "GET"
	}
	// Normalize path: ensure leading slash, strip trailing slash
	path = strings.TrimRight(path, "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	// ":id" (code) and "{id}" (OpenAPI) are one endpoint; so is "#{id}", the interpolation of a
	// path parameter in the source of a call (W13b 1e).
	path = validate.CanonicalRoutePath(strings.ReplaceAll(path, "#{", "{"))
	displayName = method + " " + path
	if method == "GRPC" {
		// A gRPC method is named package.Service/Method, as the .proto declares
		// it. The key keeps the rooted route shape (the one spelling that keeps
		// the dots of the package), the name has no leading slash.
		displayName = method + " " + strings.TrimLeft(path, "/")
	}
	prefix := strings.ToLower(method)
	if tok := addresseeToken(addressee); tok != "" {
		prefix += "-" + tok
	}
	nodeKey = canonicalNodeKey("contract:endpoint:" + domainKey + ":" + prefix + ":" + strings.ToLower(path))
	return
}

// addresseeToken writes an addressee into a key: lower case, every character
// outside [a-z0-9_-] as "-". "" for no addressee.
func addresseeToken(addressee string) string {
	addressee = strings.ToLower(strings.TrimSpace(addressee))
	if addressee == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range addressee {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func inferExternalSystemName(url string) string {
	// "http://notifications:3005/push" → "notifications"
	// "https://hooks.example.com/battles" → "hooks.example.com"
	// "${TOM_API_URL}/tom/status" → "tom-api" (env template → identity)
	u := cleanCallTarget(stripCallMethod(url))
	// The reading the network-peer gate judged is the reading that names the
	// node: one env variable in host position gives its stem whatever form it
	// was read in (os.environ["BILLING_HOST"] → "billing"), a literal host is
	// the name without scheme, userinfo, port, query or fragment.
	a := callAddressOf(url)
	if a.env != "" {
		return envHostName(a.env)
	}
	if a.env == "" && a.bad == "" && a.host != "" && !strings.ContainsAny(a.host, "${}()[]") {
		return a.host
	}
	for _, prefix := range []string{"https://", "http://", "grpc://", "grpcs://", "wss://", "ws://"} {
		u = strings.TrimPrefix(u, prefix)
	}
	// Take host part
	if idx := strings.Index(u, "/"); idx > 0 {
		u = u[:idx]
	}
	// Remove port — but not inside an unclosed ${...} template
	if idx := strings.Index(u, ":"); idx > 0 && !strings.Contains(u[idx:], "}") {
		u = u[:idx]
	}
	if name, ok := envVarServiceName(u); ok {
		return name
	}
	return u
}

// envVarRe matches an environment-variable identifier (SCREAMING_SNAKE).
var envVarRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// envVarSuffixNoise are trailing env-var name tokens that describe the KIND of
// value, not the service identity: TOM_API_URL → TOM_API.
var envVarSuffixNoise = map[string]bool{
	"URL": true, "URI": true, "BASE": true, "BASEURL": true,
	"HOST": true, "ADDR": true, "ADDRESS": true, "ENDPOINT": true, "PORT": true,
}

// envVarServiceName derives a service identity from a templated host:
//   - env vars:   "${TOM_API_URL}" / "$JERRY_API_URL" / "process.env.TOM_API_URL" → "tom-api"
//   - properties: "${tom-api.base-url}" (Spring @Value style) → "tom-api"
//
// Returns ok=false when the host is not a template reference. A bare
// SCREAMING word without wrapper or underscore (e.g. "LOCALHOST") is treated
// as a hostname, not an env var.
func envVarServiceName(host string) (string, bool) {
	h := strings.TrimSpace(host)
	// Unwrap the template/placeholder FIRST, then strip the env accessor:
	// "${process.env.AUDIT_SERVICE_URL}" carries the accessor inside the
	// wrapper, "process.env.X + '/p'" has no wrapper at all.
	hadWrapper := false
	for _, pre := range []string{"${", "$", "{"} {
		if strings.HasPrefix(h, pre) {
			h = strings.TrimPrefix(h, pre)
			hadWrapper = true
		}
	}
	h = strings.TrimSuffix(h, "}")
	if objPathRe.MatchString(h) {
		// environment.apiUrl / config.api.url: a property of the code's own
		// config object, not a service name. The config table resolves it.
		return "", false
	}
	for _, w := range []string{"process.env.", "os.environ.", "env.", "ENV."} {
		h = strings.TrimPrefix(h, w)
	}
	if h != strings.TrimSpace(host) {
		hadWrapper = true
	}

	if envVarRe.MatchString(h) {
		if !hadWrapper && !strings.Contains(h, "_") {
			return "", false
		}
		tokens := strings.Split(h, "_")
		for len(tokens) > 1 && envVarSuffixNoise[tokens[len(tokens)-1]] {
			tokens = tokens[:len(tokens)-1]
		}
		return strings.ToLower(strings.Join(tokens, "-")), true
	}

	// Property-placeholder form ("tom-api.base-url"): only when wrapped —
	// a bare dotted lowercase host is a legitimate DNS name.
	if hadWrapper {
		segs := strings.Split(h, ".")
		flat := func(s string) string {
			return strings.ToUpper(strings.NewReplacer("-", "", "_", "").Replace(s))
		}
		for len(segs) > 1 && envVarSuffixNoise[flat(segs[len(segs)-1])] {
			segs = segs[:len(segs)-1]
		}
		return strings.ToLower(strings.Join(segs, "-")), true
	}
	return "", false
}

// ownHostsForDomain builds the set of hostnames the domain considers its own
// network: the host portion of every manifest "infrastructure" address, plus
// every declared "service" name — both already materialized as graph nodes
// during discover (chronicle.domain.yaml → infra:*/service:service:* nodes),
// so no manifest object needs to be threaded into the resolver. isExternalHost
// consults this set to tell a same-domain peer from a genuine third party.
//
// The rule for infra entries, and why it is not simply "every address":
// `infrastructure:` is also where manifests declare the third-party APIs a
// domain CALLS. shared and voice list
//
//   - name: telegram-bot-api
//     type: external_api
//     address: https://api.telegram.org
//
// Folding that address into own-hosts told isExternalHost that Telegram is
// inside our own network, so an http_call to
// "https://api.telegram.org/bot<token>/sendMessage" stopped being a boundary
// and got a contract:endpoint node minted for someone else's URL — a
// bot-token-shaped path in our own graph, which the hosts field invariant
// forbids outright. Entries whose RAW declared type names a third party
// (isExternalInfraType, read back from node metadata since the node_type
// column has already been folded to the generic "infrastructure") contribute
// neither their name nor their address here.
//
// Everything else is still trusted exactly as declared: declaring a host
// under `infrastructure:` remains the documented way to tell Chronicle that
// a public FQDN is genuinely yours (see isExternalHost) — just not with a
// type that says otherwise.
func (g *Graph) ownHostsForDomain(domainKey string) map[string]bool {
	hosts := map[string]bool{}
	addHost := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			hosts[h] = true
			hosts[flattenName(h)] = true
		}
	}

	services, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "service"})
	for _, s := range services {
		addHost(s.Name)
	}

	infras, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "infra"})
	for _, n := range infras {
		// A declared third party is not our network — see this function's
		// doc comment for the Telegram/Twilio case that made this a rule.
		if isExternalInfraType(manifestInfraType(n.Metadata)) {
			continue
		}
		addHost(n.Name)
		// The raw address/name lives on QualifiedName (manifest.InfraEntry.
		// AddressOrName, stamped verbatim by discover.go/save_manifest) —
		// NOT NodeKey. NodeKey's name segment is canonicalized (port colon
		// folded to a dash by InfraNodeKey, then dots/case folded by
		// validate.NormalizeNodeKey), so it can no longer be reverse-parsed
		// into a bare hostname the way an http_call target is; pull the
		// address's host from QualifiedName the same way instead.
		addr := n.QualifiedName
		for _, prefix := range []string{"https://", "http://", "grpc://", "grpcs://"} {
			addr = strings.TrimPrefix(addr, prefix)
		}
		if idx := strings.Index(addr, "/"); idx >= 0 {
			addr = addr[:idx]
		}
		if idx := strings.Index(addr, ":"); idx > 0 {
			addr = addr[:idx]
		}
		addHost(addr)
	}
	return hosts
}

// ownPackagesForDomain builds the map the "dependency" fact handler uses to
// tell an INTRA-repo dependency (a sibling package this same domain
// publishes) from a third-party one: flattenName(package) → the canonical
// service:service node key it must attach to.
//
// Two sources, because either one alone is incomplete:
//   - the domain's existing active service nodes — packages declared by an
//     earlier scan, or by the manifest;
//   - every declares_service fact in the batch about to be resolved — a
//     sibling package.json resolved AFTER the manifest that depends on it.
//     File order within a resolve pass is not a contract (allFiles is sorted
//     by fact-kind heuristics), so a store lookup at use time would resolve
//     the same monorepo differently depending on which package.json happened
//     to sort first.
//
// Keys are flattened (flattenName) to match findServiceByFlatName /
// mergeExternalSystemsIntoServices: the same identity policy every other
// service lookup in this file uses. Real scoped npm names keep their scope
// in the flattened form ("@okeep/ui" → "okeepui"), so a dependency on
// "@okeep/ui" cannot collide with a service plainly named "ui".
func (g *Graph) ownPackagesForDomain(domainKey string, allFiles []fileFacts) map[string]string {
	own := map[string]string{}
	add := func(name, nodeKey string) {
		flat := flattenName(name)
		if flat == "" || nodeKey == "" {
			return
		}
		if _, exists := own[flat]; !exists {
			own[flat] = nodeKey
		}
	}

	services, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service"})
	for _, s := range services {
		if s.NodeType != "service" || s.Status != "active" {
			continue
		}
		add(s.Name, s.NodeKey)
		add(s.NodeKey[strings.LastIndex(s.NodeKey, ":")+1:], s.NodeKey)
	}

	for _, ff := range allFiles {
		for _, f := range ff.facts {
			if f.Kind != "declares_service" || f.To == "" {
				continue
			}
			add(f.To, declaredServiceKey(domainKey, f))
		}
	}
	g.addPublishedPackages(domainKey, allFiles, add)
	return own
}

// isExternalHost decides whether an http_call fact's target points outside
// the domain's own network — a genuine third party that must stay an
// external_system boundary — or is internal-shaped and eligible for the
// existing endpoint-materialization / CALLS_ENDPOINT matching path.
//
// The rule (documented per the Task 5 brief):
//   - No scheme (a relative URL like "/jerry/status", or a bare template with
//     no host) → internal: it targets the calling service itself.
//   - The resolved host — after stripping scheme/port and, for a template
//     reference like "${TOM_API_URL}", resolving it via envVarServiceName —
//     matches one of ownHosts (a declared service name or a manifest infra
//     address) → internal.
//   - Otherwise, a host containing a dot (a real DNS FQDN — api.telegram.org,
//     comms.twilio.com) that matched nothing internal → EXTERNAL. Real
//     third-party APIs are almost always addressed by a multi-label public
//     domain; err on the side of external here per the brief, even though a
//     service that calls its own public FQDN would also be misclassified —
//     see the Task 5 report's self-review for that case and its mitigation
//     (declare the host in chronicle.domain.yaml infrastructure/services).
//   - Otherwise (a bare short hostname with no dot, unmatched — the classic
//     docker-compose/k8s in-cluster DNS shape) → internal-shaped: treated as
//     an undeclared same-domain peer / cross-repo federation candidate, same
//     as before this change.
func isExternalHost(ownHosts map[string]bool, target string) bool {
	a := callAddressOf(target)
	if !peerCallSchemes[a.scheme] {
		return false // relative URL / unwrapped template — same service
	}
	if a.env != "" {
		return false // a variable: its stem is a service name, never a public host
	}
	host := a.host
	name := strings.ToLower(host)
	if resolved, ok := envVarServiceName(host); ok {
		name = strings.ToLower(resolved)
	}
	if ownHosts[name] || ownHosts[flattenName(name)] {
		return false
	}
	return strings.Contains(host, ".")
}

// buildDependencyAssertion picks the right assertion kind based on file extension.
// Claude often reports "dependency" facts from .ts files (should be import_specifier)
// or .yml files (should be yaml_key_exists). We derive the correct kind from the file type.
func buildDependencyAssertion(filePath string, fact Fact) (assertionKind string, assertionJSON string) {
	ext := strings.ToLower(filePath)
	switch {
	case strings.HasSuffix(ext, ".json"):
		// Single actual section (SQ-Contract 2 axis 1): the evidence records
		// WHERE in the manifest this dependency was declared, not every
		// section it could theoretically appear in. Callers that already
		// defaulted fact.Section (the resolveOneFact "dependency" case) pass
		// it through as-is; a caller that didn't gets "dependencies" here too.
		section := fact.Section
		if section == "" {
			section = "dependencies"
		}
		a, _ := json.Marshal(map[string]any{
			"package":  fact.To,
			"sections": []string{section},
		})
		return "manifest_dependency", string(a)
	case strings.HasSuffix(ext, ".ts") || strings.HasSuffix(ext, ".tsx") ||
		strings.HasSuffix(ext, ".js") || strings.HasSuffix(ext, ".jsx"):
		a, _ := json.Marshal(map[string]any{
			"module":  fact.To,
			"symbols": fact.Symbols,
		})
		return "import_specifier", string(a)
	case strings.HasSuffix(ext, ".yml") || strings.HasSuffix(ext, ".yaml"):
		a, _ := json.Marshal(map[string]any{
			"path": fact.To,
		})
		return "yaml_key_exists", string(a)
	case strings.HasSuffix(ext, ".mod"):
		a, _ := json.Marshal(map[string]any{
			"module": fact.To,
		})
		return "go_module_require", string(a)
	case strings.HasSuffix(ext, ".prisma"):
		a, _ := json.Marshal(map[string]any{
			"model": fact.To,
		})
		return "prisma_model", string(a)
	default:
		// Fallback: text search
		a, _ := json.Marshal(map[string]any{
			"substring": fact.To,
		})
		return "text_contains", string(a)
	}
}

// normalizePackageName reduces an import specifier or a declared service name
// to the one spelling the key rule uses for it.
//
//	"@scope/name"      → "@scope/name"   (package identity, SQ-Contract 1:
//	"@scope/name/sub"  → "@scope/name"    scope kept verbatim, no "/"→"-")
//	"some-package"     → "some-package"
//	"socket.io"        → "socket-io"
//	"ScoreboardApi"    → "scoreboard-api"
//	"Spectators.Api"   → "spectators-api"
//
// It normalizes through validate.NormalizeQualifiedName rather than
// strings.ToLower. Lowercasing is correct for npm (package names are lowercase
// by spec, so it is identity there) but wrong for the OTHER producer of this
// function's input: declares_service from a .csproj emits "ScoreboardApi", and
// lowercasing destroys the word boundary before the key rule can see it —
// minting "scoreboardapi" for a service every key reference spells
// "scoreboard-api". graph_hygiene's name comparison gets the same benefit: a
// declared "ScoreboardApi" and a manifest "scoreboard-api" now compare equal.
func normalizePackageName(pkg string) string {
	return validate.NormalizeQualifiedName(inferNameFromImport(pkg))
}

// normalizeControllerBase converts a controller identifier to a URL route prefix.
// When the LLM emits a class name ("TomController") instead of the NestJS @Controller
// argument ("tom"), we strip the "Controller"/"Gateway" suffix and lowercase to recover
// the conventional base path. If the value is already lowercase (e.g. "tom", "arena"),
// it is returned unchanged.
//
//	"tom"             → "tom"
//	"TomController"   → "tom"
//	"ArenaGateway"    → "arena"
//	"api/v1"          → "api/v1"
func normalizeControllerBase(base string) string {
	if base == "" {
		return ""
	}
	for _, suffix := range lexicon.Default().Routes.ClassBaseSuffixes {
		if strings.HasSuffix(base, suffix) {
			return strings.ToLower(strings.TrimSuffix(base, suffix))
		}
	}
	return base
}

// lookupCodeNode returns true when the given name resolves to an established
// in-domain code-layer node via the same scan-index + alias resolution that
// provides/injects handlers use (resolveClassNameTarget without the create step).
// This is used by the calls_service handler (R7a) to drop CALLS_SERVICE edges
// for local DI references.
func lookupCodeNode(g *Graph, domainKey, name string) bool {
	if name == "" {
		return false
	}
	dotCase := normalizePascalCase(name)
	flat := flattenName(name)

	// 1. Scan-file index — covers files that were scanned (even zero-fact).
	if fp := g.scanFileIndex.byClassName[name]; fp != "" {
		return true
	}
	if fp := g.scanFileIndex.byStem[strings.ToLower(dotCase)]; fp != "" {
		return true
	}

	// 2. Alias lookup (class_name, file_stem aliases registered during node creation).
	if aliasNodes, err := g.store.FindCodeNodesByAlias(domainKey, name, ""); err == nil && len(aliasNodes) > 0 {
		return true
	}
	if aliasNodes, err := g.store.FindCodeNodesByAlias(domainKey, dotCase, ""); err == nil && len(aliasNodes) > 0 {
		return true
	}

	// 3. Existing code-layer nodes matched by flattened name or key suffix.
	for _, nodeType := range []string{"provider", "controller", "module"} {
		nodes, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: nodeType})
		for _, n := range nodes {
			if n.Layer != "code" {
				continue
			}
			if flattenName(n.Name) == flat {
				return true
			}
			// Also match on the last path segment of a path-keyed node key.
			keyParts := strings.Split(n.NodeKey, ":")
			if len(keyParts) > 0 {
				lastPart := keyParts[len(keyParts)-1]
				if flattenName(filepath.Base(lastPart)) == flat || flattenName(lastPart) == flat {
					return true
				}
			}
		}
	}

	return false
}

// findServiceByFlatName returns the active service node in the domain whose
// flattened name (or key leaf) equals the flattened candidate, or nil.
func (g *Graph) findServiceByFlatName(domainKey, name string) *store.NodeRow {
	flat := flattenName(name)
	if flat == "" {
		return nil
	}
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service"})
	if err != nil {
		return nil
	}
	for i := range nodes {
		n := nodes[i]
		if n.NodeType != "service" || n.Status != "active" {
			continue
		}
		leaf := n.NodeKey[strings.LastIndex(n.NodeKey, ":")+1:]
		if flattenName(n.Name) == flat || flattenName(leaf) == flat {
			return &n
		}
	}
	return nil
}

// qualifiedNameOf returns everything after the third colon of a node key —
// the entity's own name inside layer:type:domain:qualified_name.
//
// A qualified name may itself contain colons (an endpoint is
// contract:endpoint:d:get:/a/items), so this splits off the three fixed
// segments rather than taking the last field.
func qualifiedNameOf(nodeKey string) string {
	parts := strings.SplitN(nodeKey, ":", 4)
	if len(parts) < 4 {
		return ""
	}
	return strings.TrimSpace(parts[3])
}

// isCodeKey reports whether a key names a node in the code layer — the only
// layer whose key embeds the type a file turned out to be, and so the only one
// where a file changing shape asks for a different key.
func isCodeKey(nodeKey string) bool {
	return strings.HasPrefix(nodeKey, "code:")
}

// activeCodeNodeForFile finds this domain's current code node for a file path,
// whatever type it is keyed as. Exactly one is expected; when the graph already
// holds more (from before the rekey below existed) the first by key is taken,
// so the choice is at least stable across runs.
//
// The file's node is first looked for under the stem its key uses, which is
// the same with or without the extension (codeNodeOfFile). A placeholder found
// that way (no file path yet) is the file's node only for a key that names the
// same stem. Then by file path, for a node keyed by something else.
func (g *Graph) activeCodeNodeForFile(domainKey, nodeKey, filePath string) *store.NodeRow {
	if filePath == "" {
		return nil
	}
	if n := g.codeNodeOfFile(domainKey, filePath); n != nil && nodeBelongsToFile(n, filePath) {
		if n.FilePath != "" || qualifiedNameOf(n.NodeKey) == qualifiedNameOf(nodeKey) {
			return n
		}
	}
	nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "code", Status: "active"})
	if err != nil {
		return nil
	}
	var best *store.NodeRow
	for i := range nodes {
		if nodes[i].FilePath != filePath || !isFileCodeType(nodes[i].NodeType) {
			continue
		}
		if best == nil || nodes[i].NodeKey < best.NodeKey {
			best = &nodes[i]
		}
	}
	return best
}

// importTargetFile maps an extension-less module path to the real file the
// graph has read for it, or "" when it has read none.
//
// A relative import names a module: "./x.service" is x.service.ts, .tsx, .js or
// .jsx, and which one it is is not a guess the resolver may make — a fabricated
// extension is a file_path no diff will ever name. The index is the only thing
// that knows, because it is built from files something actually extracted.
func (g *Graph) importTargetFile(resolvedPath string) string {
	if resolvedPath == "" {
		return ""
	}
	if _, ok := g.scanFileIndex.byPath[resolvedPath]; ok {
		return resolvedPath
	}
	for _, ext := range []string{".ts", ".tsx", ".js", ".jsx"} {
		if _, ok := g.scanFileIndex.byPath[resolvedPath+ext]; ok {
			return resolvedPath + ext
		}
	}
	return ""
}

// importEcosystemOfFile is the package ecosystem a source file's bare imports
// name, by extension. Empty for languages whose import specifiers are not
// package names (C# namespaces, Go import paths).
func importEcosystemOfFile(filePath string) string {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return "npm"
	case ".py":
		return "python"
	}
	return ""
}

// retireFileNodeManifestEdges deactivates active manifest-sourced DEPENDS_ON
// edges into toID whose origin is a non-service node anchored at the manifest
// file, when the manifest's service node (svcID) now carries the same claim.
// Why not pick the service up front: a model dependency fact can resolve
// before any declares_service for that manifest exists (the deps pass mints
// it later), so the service is not knowable at that moment; correcting after
// the fact keeps one rule for both orders. Goes through DeactivateEdge, so
// it journals and invalidates the edge's evidence.
func (g *Graph) retireFileNodeManifestEdges(filePath string, svcID, toID int64) {
	if svcID == 0 || toID == 0 || filePath == "" {
		return
	}
	active := true
	edges, err := g.store.ListEdges(store.EdgeFilter{
		ToNodeID: toID, EdgeType: "DEPENDS_ON", Active: &active,
		DependencySourceIn: []string{"manifest", "manifest_peer"},
	})
	if err != nil {
		g.noteEvidenceErr(err)
		return
	}
	for _, e := range edges {
		if e.FromNodeID == svcID {
			continue
		}
		from, err := g.store.GetNodeByID(e.FromNodeID)
		if err != nil || from.Layer == "service" || from.FilePath != filePath {
			continue
		}
		g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "manifest_owner_service"))
	}
}

// isNpmPackageSpecifier decides whether an injects/provides target is an npm
// package specifier. It must come from an npm-ecosystem file (Python imports
// are dotted, never slashed; C# and Go names are not package names), be
// package-shaped ("@scope/pkg[/sub]" or "pkg/sub"), and not look like a path:
// no src/./.. prefix, at most one slash when unscoped, and no source-file
// extension on a subpath.
func isNpmPackageSpecifier(eco, name, pkg string) bool {
	if eco != "npm" || pkg == "" {
		return false
	}
	scoped := strings.HasPrefix(name, "@")
	if !scoped && !strings.Contains(name, "/") {
		return false
	}
	for _, p := range []string{"src/", "./", "../", "/"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	if scoped {
		if !strings.Contains(pkg, "/") {
			return false // "@decorator" is not a scoped package
		}
	} else if strings.Count(name, "/") > 1 {
		return false
	}
	if _, sub := ParsePackageSpecifier(name); sub != "" {
		switch strings.ToLower(path.Ext(sub)) {
		case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".json", ".py", ".cs", ".go", ".css", ".scss", ".svg":
			return false
		}
	}
	return true
}

// httpTarget is an http_call target after the config table was applied.
type httpTarget struct {
	target     string
	pathOnly   bool           // no host: neither an external_system nor a CALLS_SERVICE
	unresolved *UnresolvedRef // the host is a symbol nothing could resolve

	// cfg is the config entry the host came from; codeText is what the calling
	// line says instead of the host (env var name, config key, environment.apiUrl,
	// or the path a typed client is called with). Both are empty for a call whose
	// host is written in the code.
	cfg      *ConfigEntry
	codeText string

	// hostPattern is a computed host ("{tenant.region}.sensors.acme.internal"):
	// target then carries the host's literal suffix. pathPattern is the path
	// with its unknown pieces as ** ("" when every piece is known).
	hostPattern string
	pathPattern string
}

// unresolvedCall records a call the resolver refuses to link, deterministic
// pass or not.
func (g *Graph) unresolvedCall(filePath, name, why, code string) *UnresolvedRef {
	if ref := g.detNoteUnresolved(filePath, "http_call", name, nil); ref != nil {
		ref.Code = code
		return ref
	}
	return &UnresolvedRef{FromFile: filePath, Kind: "http_call", Target: name, Reason: why, Code: code}
}

// classifyHTTPTarget gives an http_call target a host where the config table
// knows one. A target that is only a symbol (Configuration["A:B"],
// ${environment.apiUrl}, process.env.X) is replaced by the table's URL; a path
// with no host takes the base address of the typed client the calling class is
// registered with; a symbol nothing resolves is reported unresolved and never
// becomes a node named after the symbol.
func (g *Graph) classifyHTTPTarget(filePath string, fact Fact) httpTarget {
	t := g.classifyHTTPTargetRaw(filePath, fact)
	if g.domainConfig == nil || len(g.domainConfig.Aliases) == 0 || t.target == "" {
		return t
	}
	// scan.yaml aliases: a host name that stands for a service is rewritten to
	// the service name, so the call resolves to it like any host that is one.
	if u, err := url.Parse(strings.TrimSpace(t.target)); err == nil && u.Host != "" {
		for _, a := range g.domainConfig.Aliases {
			if strings.EqualFold(u.Hostname(), a.Host) {
				if p := u.Port(); p != "" {
					u.Host = a.Service + ":" + p
				} else {
					u.Host = a.Service
				}
				t.target = u.String()
				break
			}
		}
	}
	return t
}

// classifyHTTPTargetRaw reads the target the way the config pass always did
// (classifyHTTPTargetOld); a target that pass cannot place is read again by the
// value resolver, which says what the code makes of the pieces the model wrote
// as an expression. A host with computed parts is a pattern, never dropped.
func (g *Graph) classifyHTTPTargetRaw(filePath string, fact Fact) httpTarget {
	if fact.Origin == configUseOrigin || fact.Origin == callSiteOrigin || g.valRetry {
		return g.classifyHTTPTargetOld(filePath, fact)
	}
	if t, ok := g.hostPatternTarget(filePath, fact); ok {
		return t
	}
	t := g.classifyHTTPTargetOld(filePath, fact)
	exprTarget := strings.Contains(fact.Target, "${") || strings.Contains(fact.Target, "#{")
	if t.unresolved == nil && exprTarget && !t.pathOnly {
		// the old reading placed a host; it stands when that host is a peer
		if ok, _ := networkPeer(peerHTTPCall, t.target, g.peerKnowledge(g.currentDomain, filePath)); !ok {
			t.unresolved = nil
		} else {
			return t
		}
	} else if t.unresolved == nil && !(t.pathOnly && exprTarget) {
		return t
	}
	res := g.resolver()
	v := res.ResolveTarget(filePath, fact.Target, fact.Line)
	canon := v.Canonical()
	if !v.Bound() || canon == strings.TrimSpace(fact.Target) {
		for _, n := range v.Notes {
			g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, n.Code, n.Detail)
		}
		return t
	}
	re := fact
	re.Target = strings.ReplaceAll(canon, "{?}", "{_}")
	g.valRetry = true
	t2 := g.classifyHTTPTargetOld(filePath, re)
	g.valRetry = false
	if t2.unresolved != nil || t2.pathOnly {
		return t
	}
	for _, n := range v.Notes {
		g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, n.Code, n.Detail)
	}
	g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeValResolved, strings.TrimSpace(fact.Target)+" -> "+canon)
	if strings.Contains(canon, "{?}") {
		t2.pathPattern = v.Address().PathPattern()
		g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeCallPartial, "path pattern "+t2.pathPattern)
	}
	if t2.cfg == nil {
		t2.cfg = v.Entry
	} else if te, ok := traceEntryOfValue(v, canon); ok && !sameConfigEntry(*t2.cfg, te) {
		// the text lookup found another entry of the same host: the trace says which one the code read
		t2.cfg, t2.codeText = &te, ""
	}
	return t2
}

// hostPatternTarget handles an address whose host has computed parts
// (https://{tenant.region}.sensors.acme.internal/v3/x): the call is to the
// host's literal suffix, kept as a pattern.
func (g *Graph) hostPatternTarget(filePath string, fact Fact) (httpTarget, bool) {
	raw := strings.TrimSpace(stripCallMethod(fact.Target))
	m := peerURLSchemeRe.FindStringSubmatch(raw)
	if m == nil {
		return httpTarget{}, false
	}
	v := litValue(raw)
	if strings.Contains(raw, "${") {
		v = g.resolver().ResolveTarget(filePath, raw, fact.Line)
	}
	a := v.Address()
	if a.HostPattern == "" || !peerComputedHostOK(a.HostPattern) {
		return httpTarget{}, false
	}
	suffix := strings.TrimLeft(a.HostPattern[strings.LastIndex(a.HostPattern, "}")+1:], ".")
	path := strings.TrimPrefix(v.Canonical(), a.Scheme+"://"+a.HostPattern)
	t := httpTarget{target: a.Scheme + "://" + suffix + path, hostPattern: a.HostPattern}
	g.noteFact(StageResolve, filePath, fact, OutcomeRewritten, CodeValHostPattern, a.HostPattern+" -> "+suffix)
	return t, true
}

func (g *Graph) classifyHTTPTargetOld(filePath string, fact Fact) httpTarget {
	raw := fact.Target
	// The address is read once, by the parser the gate, the name, the path and
	// the external-host test read it with. What the config pass knows beyond
	// it (config keys, config-object properties, indexers, typed clients) is
	// decided below, on what the parser did not recognise.
	a := callAddressOf(raw)
	switch {
	case a.template:
		// A variable with more text glued to it: no value of the variable is
		// the host of this address, whether the config table has one or not.
		return httpTarget{unresolved: g.unresolvedCall(filePath, strings.TrimSpace(raw), a.bad, CodeCallTemplateHost)}
	case a.env != "" && fact.Origin != configUseOrigin:
		// One variable is the whole host, with or without scheme and port. A
		// value the config pass has wins: the call goes where it points.
		if e, ok := g.domainConfig.lookup(filePath, a.env); ok {
			return httpTarget{target: e.URL + a.path, cfg: &e, codeText: a.env}
		}
		if hv, ok := g.domainConfig.hostValue(filePath, a.env); ok && g.currentDomain != "" && g.peerNameResolves(g.currentDomain, hv.Host) {
			return httpTarget{target: "http://" + hv.Host + a.path}
		}
		return httpTarget{target: raw} // the variable's name still names the service
	case a.scheme == "" && a.bad == "" && net.ParseIP(a.host) != nil:
		return httpTarget{target: raw} // "[::1]:8080/x", "10.0.0.5:8080"
	}
	if a.scheme != "" {
		if fact.Origin == configUseOrigin && fact.Text != "" {
			sym := fact.Text
			if fact.ConfigSymbol != "" {
				sym = fact.ConfigSymbol
			}
			if _, _, e, ok := g.domainConfig.ResolveSymbol(filePath, sym); ok {
				return httpTarget{target: raw, cfg: &e, codeText: fact.Text}
			}
		}
		if u, err := url.Parse(strings.TrimSpace(cleanCallTarget(raw))); err == nil && u.Hostname() != "" {
			// The entry the value resolver read the sink's address from is the call's entry; the
			// text of the address is never looked up again to find another (W13b 1e).
			if te, ok := traceEntryOf(fact, raw); ok {
				return httpTarget{target: raw, cfg: &te, codeText: g.traceEntryText(filePath, fact, te, u.Hostname(), u.Port())}
			}
			if e, text, ok := g.hostFromConfigSymbol(filePath, fact, u.Hostname(), u.Port(), u.EscapedPath()); ok {
				return httpTarget{target: raw, cfg: &e, codeText: text}
			}
		}
		return httpTarget{target: raw}
	}
	if rel, ok := g.relativeBrowserURL(filePath, raw); ok {
		return httpTarget{target: rel, pathOnly: true}
	}
	base, rest := SplitCallTarget(raw)
	if base == "" {
		if rest == "" {
			return httpTarget{target: raw}
		}
		if e, ok := g.domainConfig.ClientBase(filePath, fact.From, inferNameFromPath(filePath)); ok {
			return httpTarget{target: e.URL + rest, cfg: &e, codeText: rest}
		}
		return httpTarget{target: rest, pathOnly: true}
	}
	kind, key, e, ok := g.domainConfig.ResolveSymbol(filePath, base)
	if kind == SymNone {
		// A bare config key ("Services:PricingApi", "api.url") written without
		// an accessor: the table's value is the host; a key segment never is.
		if be, bok := g.domainConfig.lookup(filePath, base); bok && (isConfigKeyShaped(base) || strings.ContainsAny(base, "._") || hostIsName(base)) {
			return httpTarget{target: be.URL + rest, cfg: &be, codeText: strings.TrimSpace(base)}
		}
		if isConfigKeyShaped(base) && !declaredCallKeyNamed(fact, base) {
			return httpTarget{unresolved: g.unresolvedCall(filePath, strings.TrimSpace(raw),
				"the call address is a configuration key with no value in the repository's config files", CodeCallConfigUnresolved)}
		}
	}
	if kind == SymNone {
		// The model wrote the configured host itself as the target. When the
		// line does not carry that host but carries a symbol the table maps to
		// it, the call is a substituted one.
		host := base
		if i := strings.LastIndex(host, ":"); i > 0 {
			host = host[:i]
		}
		port := ""
		if i := strings.LastIndex(base, ":"); i > 0 && peerPortRe.MatchString(base[i+1:]) {
			port = base[i+1:]
		}
		if he, text, hok := g.hostFromConfigSymbol(filePath, fact, host, port, rest); hok {
			return httpTarget{target: he.URL + rest, cfg: &he, codeText: text}
		}
	}
	switch kind {
	case SymEnv, SymConfig:
		if ok {
			return httpTarget{target: e.URL + rest, cfg: &e, codeText: configCodeText(base, key)}
		}
		if kind == SymEnv {
			return httpTarget{target: raw} // the variable's name still names the service
		}
	case SymUnknown:
	default:
		return httpTarget{target: raw}
	}
	if name, ok := declaredCallKeyService(fact, base); ok {
		// The annotation of a declarative client states the call and names the
		// property that holds its address; the repository's config files do not
		// have a value for it. The key names the service.
		return httpTarget{target: "http://" + name + rest}
	}
	return httpTarget{unresolved: g.unresolvedCall(filePath, strings.TrimSpace(raw),
		"the call address is a configuration symbol with no value in the repository's config files", CodeCallConfigUnresolved)}
}

// maxConfigSourceRead caps how much of a source file hostFromConfigSymbol reads.
const maxConfigSourceRead = verify.EndpointPathReadLimit

// readSourceForConfig reads a repo-relative source file under the scan's repo
// root (the config table's Root, else ProjectRoot()), at most 256 KB, once per
// resolve.
func (g *Graph) readSourceForConfig(filePath string) (string, bool) {
	if src, ok := g.srcCache[filePath]; ok {
		return src, true
	}
	var b []byte
	if g.channelSourceReader != nil && !filepath.IsAbs(filePath) {
		// the structural phase reads the commit it scans: what the passes read is that commit's text, not
		// whatever the working tree holds now (a local edit is no fact of the commit)
		rb, err := g.channelSourceReader(filePath)
		if err != nil {
			return "", false
		}
		b = rb
	} else {
		full := filePath
		if !filepath.IsAbs(full) {
			root := ""
			if g.domainConfig != nil {
				root = g.domainConfig.Root
			}
			if root == "" {
				root = ProjectRoot()
			}
			full = filepath.Join(root, filepath.FromSlash(filePath))
		}
		f, err := os.Open(full)
		if err != nil {
			return "", false
		}
		defer f.Close()
		b, err = io.ReadAll(io.LimitReader(f, maxConfigSourceRead+1))
		if err != nil {
			return "", false
		}
	}
	if len(b) > maxConfigSourceRead {
		b = b[:maxConfigSourceRead]
		g.note(Disposition{File: filePath, Kind: "source", Origin: OriginConfig, Stage: StageResolve, Outcome: OutcomeKept, Code: CodeSourceTruncated,
			Detail: fmt.Sprintf("read only the first %d bytes", maxConfigSourceRead)})
	}
	if g.srcCache == nil {
		g.srcCache = map[string]string{}
	}
	g.srcCache[filePath] = string(b)
	return string(b), true
}

// hostFromConfigSymbol handles a call whose target is a host of the config
// table written as such. If the source file does not contain the host but
// contains a symbol that maps to it (env var name, config key, or the call path
// of the typed client registered for the host), it returns that entry and the
// text the code line holds instead. A file that has the host literally keeps
// the plain behaviour.
//
// A host says which entry only when it says it alone (W13b 1e): an entry whose
// value states another port than the address is not the address's entry; a
// symbol that stands elsewhere in the file is not the call's symbol when a
// symbol of another entry of the host stands on the call's own lines; and when
// two entries still qualify none is taken (a ledger row names them).
func (g *Graph) hostFromConfigSymbol(filePath string, fact Fact, host, port, rest string) (ConfigEntry, string, bool) {
	cfg := g.domainConfig
	if cfg == nil || host == "" {
		return ConfigEntry{}, "", false
	}
	src, rok := g.readSourceForConfig(filePath)
	if !rok {
		return ConfigEntry{}, "", false
	}
	cands := g.entryCandidates(filePath, fact, src, host, port)
	if len(cands) > 1 {
		names := make([]string, 0, len(cands))
		for _, c := range cands {
			names = append(names, c.e.Key+" ("+c.e.File+")")
		}
		sort.Strings(names)
		g.noteFact(StageResolve, filePath, fact, OutcomeKept, CodeCallEntryTied,
			"the entries "+strings.Join(names, ", ")+" all read as the address of host "+host+" and none is taken")
		return ConfigEntry{}, "", false
	}
	if len(cands) == 1 {
		return cands[0].e, cands[0].sym, true
	}
	if be, ok := cfg.ClientBase(filePath, fact.From, inferNameFromPath(filePath)); ok && strings.EqualFold(be.Host, host) {
		if rest != "" && strings.Contains(src, rest) {
			return be, rest, true
		}
		if be.Key != "" && containsWord(src, be.Key) {
			return be, be.Key, true
		}
	}
	return ConfigEntry{}, "", false
}

// entryCand is an entry of the config table a call's address may be read from,
// with the symbol of it that stands in the calling file.
type entryCand struct {
	e   ConfigEntry
	sym string
}

// entryCandidates lists the entries of the host whose symbol stands in src. The
// host is compared with the port when the address states one; the symbols that
// stand on the lines of the call's own statement win over those found anywhere
// else in the file; spellings of one entry (the same key in another case, same
// value, same file) are one entry.
func (g *Graph) entryCandidates(filePath string, fact Fact, src, host, port string) []entryCand {
	cfg := g.domainConfig
	var all, near []entryCand
	lo, hi := g.callStatementLines(filePath, fact.Line)
	lines := strings.Split(src, "\n")
	onLines := func(sym string) bool {
		if lo <= 0 {
			return false
		}
		for l := lo; l <= hi && l <= len(lines); l++ {
			if containsWord(lines[l-1], sym) {
				return true
			}
		}
		return false
	}
	for _, e := range cfg.Entries {
		if !strings.EqualFold(e.Host, host) {
			continue
		}
		got, ok := cfg.lookup(filePath, e.Key)
		if !ok || !strings.EqualFold(got.Host, host) {
			continue
		}
		if p := entryPort(got.URL); port != "" && p != "" && p != port {
			continue // the entry's value states another port than the address
		}
		syms := []string{e.Key}
		if i := strings.LastIndexAny(e.Key, ":."); i >= 0 && i < len(e.Key)-1 {
			// The last segment ("Pricing" of "Services:Pricing") is a weak
			// symbol: only when it is long enough and the source sits under
			// the config file's directory.
			if seg := e.Key[i+1:]; len(seg) >= 5 && fileUnderDir(filePath, got.Dir) {
				syms = append(syms, seg)
			}
		}
		for _, c := range syms {
			if !containsWord(src, c) {
				continue
			}
			dup := false
			for _, o := range all {
				if sameConfigEntry(o.e, got) {
					dup = true
					break
				}
			}
			if !dup {
				all = append(all, entryCand{got, c})
				if onLines(c) {
					near = append(near, entryCand{got, c})
				}
			}
			break
		}
	}
	if len(near) > 0 {
		return near
	}
	return all
}

// sameConfigEntry says two entries are one: the same value in the same file
// under a key that differs at most in case.
func sameConfigEntry(a, b ConfigEntry) bool {
	return strings.EqualFold(a.Key, b.Key) && a.URL == b.URL && a.File == b.File
}

// entryPort is the port an entry's value states ("" when it states none).
func entryPort(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Port()
}

// callStatementLines is the line range of the statement that holds a call's line:
// the lines of the calls that span it (a call written over several rows), at
// least the line itself. 0, 0 when the file has no lexical model.
func (g *Graph) callStatementLines(filePath string, line int) (int, int) {
	if line <= 0 {
		return 0, 0
	}
	lo, hi := line, line
	if f := g.codeFile(filePath); f != nil {
		for _, c := range f.Calls {
			if c.Decl || c.Line > line || c.EndLine < line || c.EndLine-c.Line > 40 {
				continue
			}
			if c.Line < lo {
				lo = c.Line
			}
			if c.EndLine > hi {
				hi = c.EndLine
			}
		}
	}
	return lo, hi
}

// traceEntryOf is the config entry the value resolver read a call's request-sink
// address from: the sink's address begins with an entry of the table, and the
// text being classified is that address.
func traceEntryOf(fact Fact, raw string) (ConfigEntry, bool) {
	if fact.site == nil {
		return ConfigEntry{}, false
	}
	return traceEntryOfValue(fact.site.URL, raw)
}

func traceEntryOfValue(v Value, raw string) (ConfigEntry, bool) {
	if v.Entry == nil || len(v.Parts) == 0 || v.Parts[0].Kind != PartEntry || v.Parts[0].Text == "" {
		return ConfigEntry{}, false
	}
	r := strings.ToLower(strings.TrimSpace(cleanCallTarget(raw)))
	if !strings.HasPrefix(r, strings.ToLower(v.Parts[0].Text)) {
		return ConfigEntry{}, false
	}
	return *v.Entry, true
}

// traceEntryText is the text the calling file holds for the entry the trace gave:
// the key (or its last segment) as it stands in the file, "" when it does not.
func (g *Graph) traceEntryText(filePath string, fact Fact, e ConfigEntry, host, port string) string {
	src, ok := g.readSourceForConfig(filePath)
	if !ok || g.domainConfig == nil {
		return ""
	}
	for _, c := range g.entryCandidates(filePath, fact, src, host, port) {
		if sameConfigEntry(c.e, e) {
			return c.sym
		}
	}
	return ""
}

// containsWord says whether sym occurs in src as a whole word: not flanked by
// a letter, digit or underscore.
func containsWord(src, sym string) bool {
	if sym == "" {
		return false
	}
	for from := 0; from <= len(src); {
		i := strings.Index(src[from:], sym)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(sym)
		if (i == 0 || !isWordByte(src[i-1])) && (end >= len(src) || !isWordByte(src[end])) {
			return true
		}
		from = i + 1
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// fileUnderDir says whether the repo-relative file sits in dir or below it
// ("" and "." mean the repo root).
func fileUnderDir(file, dir string) bool {
	d := path.Clean(filepath.ToSlash(dir))
	if d == "." || d == "/" || dir == "" {
		return true
	}
	f := path.Clean(filepath.ToSlash(file))
	return f == d || strings.HasPrefix(f, d+"/")
}

// configCodeText is the text of a config-derived call address as it stands on
// the calling line: the variable name for an env access, the key as written for
// an indexer / getter, "environment.apiUrl" for a config object property.
func configCodeText(base, key string) string {
	inner := strings.TrimSpace(base)
	for {
		switch {
		case strings.HasPrefix(inner, "${") && strings.HasSuffix(inner, "}"):
			inner = strings.TrimSpace(inner[2 : len(inner)-1])
			continue
		case strings.HasPrefix(inner, "{") && strings.HasSuffix(inner, "}"):
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
			continue
		case strings.HasPrefix(inner, "$") && len(inner) > 1:
			inner = inner[1:]
			continue
		}
		break
	}
	if strings.Contains(inner, key) {
		if objPathRe.MatchString(inner) && !strings.HasPrefix(inner, "this.") {
			return inner // environment.apiUrl
		}
		return key
	}
	// A nested indexer (_config["Services"]["Pricing"]) joins its parts with ":";
	// the line carries them separately, the last one names the setting.
	if ms := cfgIndexRe.FindAllStringSubmatch(inner, -1); len(ms) > 0 {
		return ms[len(ms)-1][1]
	}
	if i := strings.LastIndexAny(key, ":."); i >= 0 && i < len(key)-1 {
		return key[i+1:]
	}
	return key
}

// configEvidence records the second claim of a config-derived call: the config
// file line that holds the address names the host.
func (g *Graph) configEvidence(edgeKey string, e *ConfigEntry, fact Fact, method string, conf float64, revisionID int64, extractorID string) {
	if e == nil || e.File == "" || e.Host == "" {
		return
	}
	sub := e.Host
	if u, err := url.Parse(e.URL); err == nil && u.Host != "" {
		sub = u.Host // host[:port], as the file writes it
	}
	assertion, _ := json.Marshal(map[string]any{
		"substring": sub,
		"url":       fact.Target,
		"method":    method,
		"config":    e.Key,
	})
	_, _ = g.resolverEdgeEvidence(edgeKey, validate.EvidenceInput{
		TargetKind: "edge", SourceKind: "file", FilePath: e.File,
		ExtractorID: extractorID, ExtractorVersion: "1.0",
		ASTRule:    store.ConfigValueRule,
		Confidence: conf, RevisionID: revisionID,
		AssertionKind: "text_contains", Assertion: string(assertion),
	})
}

// hostIsOwn says whether the host name is one the domain declared as its own.
func (g *Graph) hostIsOwn(name string) bool {
	n := strings.ToLower(name)
	return g.domainOwnHosts[n] || g.domainOwnHosts[flattenName(n)]
}

// A caller or retired declaration cannot establish ownership. When the
// host is known, match a whole service/path component of the exposing node.
// A shorter host can be a different deployment (e.g. orders vs orders-api).
func (g *Graph) endpointHasOwner(epID int64, host string) bool {
	active := true
	edges, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: epID, EdgeType: "EXPOSES_ENDPOINT", Active: &active})
	if err != nil {
		return false
	}
	want := flattenName(host)
	for _, e := range edges {
		if host == "" {
			return true
		}
		parts := strings.SplitN(e.FromNodeKey, ":", 4)
		if len(parts) != 4 || want == "" {
			continue
		}
		for _, component := range strings.Split(filepath.ToSlash(parts[3]), "/") {
			if flattenName(component) == want {
				return true
			}
		}
	}
	return false
}

// isConfigKeyShaped says a scheme-less call base is a configuration key
// ("Services:PricingApi", "Services__Pricing") rather than host[:port]: it has
// a ":" followed by something that is not a port number, or a "__" separator.
func isConfigKeyShaped(base string) bool {
	b := strings.TrimSpace(base)
	if strings.Contains(b, "__") {
		return true
	}
	i := strings.Index(b, ":")
	if i <= 0 || i == len(b)-1 {
		return false
	}
	for _, r := range b[i+1:] {
		if r < '0' || r > '9' {
			return true
		}
	}
	return false
}

// configUseOrigin marks the http_call facts the resolver derives from the
// config table's constructor / factory uses (never from the model).
const configUseOrigin = "config-use"

// injectConfigUses adds, to each extracted file the scan saw passing a config
// value to a constructor or client factory, an http_call to that value's host:
// `new NotifyClient(process.env.NOTIFY_SVC_URL)` is a call to the configured
// service even though the file never issues a request itself. Only a value the
// config table holds a host for becomes a fact.
func (g *Graph) injectConfigUses(files []fileFacts, domainKey string) []fileFacts {
	before := configFactSet(files)
	files = g.injectConfigUsesInner(files, domainKey)
	g.noteAdded(files, before)
	return files
}

func (g *Graph) injectConfigUsesInner(files []fileFacts, domainKey string) []fileFacts {
	idx := map[string]int{}
	for i, f := range files {
		idx[f.filePath] = i
	}
	seen := map[string]bool{}
	if g.domainConfig == nil {
		return g.declaredPasses(files, idx, seen, domainKey)
	}
	g.registerApplicationNames(domainKey)
	files = g.injectRoutingConfig(files, idx, seen, domainKey)
	files = g.routingKeyFacts(files)
	files = g.injectChannelBindings(files, idx, seen)
	files = g.injectGatewayRoutes(files, idx, seen, domainKey)
	files = g.injectDeclaredCalls(files, idx, seen, domainKey)
	files = g.injectDeclaredModels(files, idx, seen, domainKey)
	files = g.matchCallSites(files, idx, seen, domainKey)
	files = g.applyRouteModel(files, idx, seen, domainKey)
	if len(g.domainConfig.Uses) == 0 {
		return files
	}
	var scanned map[string]bool // files the extraction looked at and found nothing to say about
	for _, u := range g.domainConfig.Uses {
		i, ok := idx[u.File]
		if !ok {
			// A file the model answered "no runtime architecture" for has no
			// extraction facts, yet it builds a client from a configured
			// address: the use is the fact.
			if scanned == nil {
				scanned = g.coveredFiles(domainKey)
			}
			if !scanned[u.File] {
				g.note(Disposition{File: u.File, Line: u.Line, Kind: "http_call", Origin: OriginConfig, Stage: StageInject,
					Outcome: OutcomeDropped, Code: CodeAddFileNotScanned,
					Detail: "the scan has no coverage row for the file: " + u.Text})
				continue
			}
			files = append(files, fileFacts{filePath: u.File})
			i = len(files) - 1
			idx[u.File] = i
		}
		_, _, e, ok := g.domainConfig.ResolveSymbol(u.File, u.Symbol)
		if !ok {
			continue
		}
		if g.baseServed[u.File+":"+itoa(u.Line)] {
			// the line gives a client its base; the sinks that use the client are the calls
			g.note(Disposition{File: u.File, Line: u.Line, Kind: "http_call", Origin: OriginConfig, Stage: StageInject,
				Outcome: OutcomeDropped, Code: CodeCallBaseOnly,
				Detail: "client setup: request sinks of the repository send through this base: " + u.Text})
			continue
		}
		base := e.URL
		if j := strings.Index(base, "://"); j >= 0 {
			if k := strings.Index(base[j+3:], "/"); k >= 0 {
				base = base[:j+3+k]
			}
		}
		k := u.File + "\x00" + base
		if seen[k] {
			continue
		}
		seen[k] = true
		if sent, by, code := g.addressSentBySink(domainKey, e.Host, u.Callee); sent {
			// a sink of the repository sends to this address: the sink's call is the fact, not the client's construction (spec W9 K11)
			g.note(Disposition{File: u.File, Line: u.Line, Kind: "http_call", Origin: OriginConfig, Stage: StageInject,
				Outcome: OutcomeDropped, Code: code,
				Detail: "a request sink sends to this address (" + by + "): " + u.Text})
			continue
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", From: inferNameFromPath(u.File), Target: base,
			Origin: configUseOrigin, Line: u.Line, Text: u.Text, ConfigSymbol: u.Symbol, Confidence: 1.0,
			Note: "configured address passed to " + u.Callee,
		})
	}
	return files
}

// injectRoutingConfig turns addresses under a routing key (a reverse proxy's
// destinations, a gateway's routes) into http_call facts of the file that
// holds them: the service forwards traffic there although no code calls it.
// The caller is the domain's one service when there is exactly one, else the
// config file's name. Returns files with the config file appended when it was
// not among them.
func (g *Graph) injectRoutingConfig(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	var owner string
	if services, _ := g.store.ListNodes(store.NodeFilter{Domain: domainKey, NodeType: "service"}); len(services) == 1 {
		owner = services[0].Name
	}
	for _, e := range g.domainConfig.Entries {
		if !e.Routing || e.File == "" {
			continue
		}
		k := e.File + "\x00" + e.Host
		if seen[k] {
			continue
		}
		seen[k] = true
		src, ok := g.readSourceForConfig(e.File)
		if !ok {
			continue
		}
		sub := e.Host
		if u, err := url.Parse(e.URL); err == nil && u.Host != "" {
			sub = u.Host
		}
		line := 0
		for n, l := range strings.Split(src, "\n") {
			if strings.Contains(strings.ToLower(l), strings.ToLower(sub)) {
				line = n + 1
				break
			}
		}
		if line == 0 {
			continue
		}
		i, ok := idx[e.File]
		if !ok {
			files = append(files, fileFacts{filePath: e.File})
			i = len(files) - 1
			idx[e.File] = i
		}
		from := owner
		if from == "" {
			from = inferNameFromPath(e.File)
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", From: from, Target: e.URL,
			Origin: configUseOrigin, Line: line, Text: sub, Confidence: 1.0,
			Note: "configured routing destination " + e.Key,
		})
	}
	return files
}

var (
	pubsubPathRe  = regexp.MustCompile(`^projects/[^/]+/(?:topics|subscriptions)/([^/]+)$`)
	awsQueueURLRe = regexp.MustCompile(`(?i)^(?:https?:)?(?://)?(?:sqs\.[a-z0-9\-]+\.amazonaws\.com|[a-z0-9\-]+\.queue\.amazonaws\.com|localhost(?::\d+)?|[a-z0-9.\-]+(?::\d+)?)/(?:[0-9]{8,14}|queue)/([A-Za-z0-9_\-.]+?)/?$`)
	awsARNRe      = regexp.MustCompile(`^arn:aws[a-z\-]*:(?:sqs|sns):[a-z0-9\-]*:[0-9]*:([A-Za-z0-9_\-.]+)$`)
)

// namingPathRe: `scheme:/a/b/Name` or `scheme:a/b/Name` of a scheme that is no web address.
var namingPathRe = regexp.MustCompile(`^(?:[a-z][a-z0-9+.-]*):/*(?:[\w.-]+/)+([\w.-]+)$`)

var (
	angleHoleRe  = regexp.MustCompile(`<([A-Za-z_][\w.]*)>`)
	formatHoleRe = regexp.MustCompile(`%[sdvq]`)
)

// canonPlaceholders spells the holes of a channel name that depends on a runtime value one way,
// `{name}`: `<region>` (how a reader writes a pattern) and `%s` (a format verb) are `{region}` and `{}`.
func canonPlaceholders(t string) string {
	if strings.ContainsAny(t, "<%") {
		t = angleHoleRe.ReplaceAllString(t, "{$1}")
		t = formatHoleRe.ReplaceAllString(t, "{}")
	}
	return t
}

// canonChannelName is the name a queue or topic goes by when the model wrote
// its address: an SQS queue URL or an SQS/SNS ARN stands for the last segment,
// which is the name every other repo uses. Any other target is unchanged.
func canonChannelName(to string) string {
	t := canonPlaceholders(strings.TrimSpace(to))
	if t != strings.TrimSpace(to) {
		to = t
	}
	if m := pubsubPathRe.FindStringSubmatch(t); m != nil {
		return m[1] // projects/corp/topics/fraud-signals
	}
	if m := awsARNRe.FindStringSubmatch(t); m != nil {
		return m[1]
	}
	if strings.Contains(t, "/") {
		if m := awsQueueURLRe.FindStringSubmatch(t); m != nil {
			return m[1]
		}
		if m := namingPathRe.FindStringSubmatch(t); m != nil && !strings.Contains(t, "://") {
			return m[1] // a naming-service path (scheme:/ns/queue/Name) stands for its last segment
		}
	}
	return to
}

// channelNameFor is the name a channel goes by: a config key or variable that
// holds a channel name (or an SQS queue URL) stands for that name, an SQS URL or
// ARN for its last segment.
func (g *Graph) channelNameFor(filePath, to string) string {
	name, _ := g.channelNameAndSource(filePath, to)
	return name
}

// channelNameAndSource is channelNameFor that also says which config entry
// supplied the name (nil when the target was written as the name itself).
func (g *Graph) channelNameAndSource(filePath, to string) (string, *ConfigEntry) {
	t := strings.TrimSpace(to)
	if g.domainConfig != nil {
		key := t
		if kind, k := ClassifyCallBase(t); (kind == SymEnv || kind == SymConfig) && k != "" {
			key = k
		}
		if e, ok := g.domainConfig.lookupChannel(filePath, key); ok {
			return canonChannelName(e.Channel), &e
		}
		// ${KEY:default}: the configured name, else the default the code writes
		if envKey, def, ok := ChannelEnvDefault(t); ok {
			if e, found := g.domainConfig.lookupChannel(filePath, envKey); found {
				return canonChannelName(e.Channel), &e
			}
			return canonChannelName(def), nil
		}
		// a constant defined in another file: Topics.ORDER_CREATED
		if k, ok := g.domainConfig.ChannelConst(t); ok {
			return canonChannelName(k.Value), &ConfigEntry{Key: strings.TrimPrefix(k.Class+"."+k.Name, "."), File: k.File, Dir: dirOf(k.File), Channel: k.Value}
		}
		// settings.damage_reported_topic: the default the settings class holds,
		// or the env file beside it
		if isSettingsAttr(t) {
			if e, ok := g.domainConfig.ChannelEntry(filePath, t); ok {
				return canonChannelName(e.Channel), &e
			}
		}
	}
	return canonChannelName(to), nil
}

// evidenceSubstring is what the file must contain to vouch for a channel edge:
// the target as the model read it, which is in the source, unless the
// canonical name is itself written there (a queue URL contains its name).
func evidenceSubstring(raw, canon string) string {
	if strings.Contains(raw, canon) {
		return canon
	}
	return strings.TrimSpace(raw)
}

// injectGatewayRoutes turns the Spring Cloud Gateway routes of the config table
// into facts of the file that declares them: an endpoint (any method) for every
// Path predicate pattern, which the gateway's service serves, and a call to the
// route's uri. A discovery address (lb://customers-service) names the module
// whose spring.application.name is that name: the name becomes an alias of the
// module's service node, so the call lands on it like any other host that is
// one of the repository's own services. A name that no module of the
// repository carries stays unresolved (never a node of its own).
func (g *Graph) injectGatewayRoutes(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || len(c.Routes) == 0 {
		return files
	}
	for _, r := range c.Routes {
		i, ok := idx[r.File]
		add := func(f Fact, key string) {
			if seen[key] {
				return
			}
			seen[key] = true
			if !ok {
				files = append(files, fileFacts{filePath: r.File})
				i = len(files) - 1
				idx[r.File] = i
				ok = true
			}
			files[i].facts = append(files[i].facts, f)
		}
		for _, p := range r.Paths {
			add(Fact{
				Kind: "endpoint", Method: "ANY", Target: p.Pattern, FromType: "service",
				Origin: configUseOrigin, Line: p.Line, Text: p.Pattern, Confidence: 1.0,
				Note: "gateway route " + r.ID,
			}, r.File+"\x00route\x00"+p.Pattern+"\x00"+fmt.Sprint(p.Line))
		}
		if r.URI == "" {
			continue // a route the proxy answers itself: an endpoint, no upstream
		}
		uriText := r.URIText
		if uriText == "" {
			uriText = r.URI
		}
		add(Fact{
			Kind: "http_call", Target: r.URI, FromType: "service",
			Origin: configUseOrigin, Line: r.URILine, Text: uriText, Confidence: 1.0,
			Note: "gateway route " + r.ID,
		}, r.File+"\x00uri\x00"+r.URI+"\x00"+fmt.Sprint(r.URILine))
	}
	return files
}

// registerApplicationNames gives each module's service node the
// spring.application.name its config declares, as a discovery name (a dns
// alias): a name two modules both carry is ambiguous and is not registered.
func (g *Graph) registerApplicationNames(domainKey string) {
	// A module often states its name twice (application.yml and
	// application-docker.yml, bootstrap.yml): count the manifests that carry a
	// name, not the config rows.
	owners := map[string]map[string]bool{}
	for _, a := range g.domainConfig.AppNames {
		name := strings.ToLower(a.Name)
		if owners[name] == nil {
			owners[name] = map[string]bool{}
		}
		owners[name][a.Manifest] = true
	}
	registered := map[string]bool{}
	for _, a := range g.domainConfig.AppNames {
		name := strings.ToLower(a.Name)
		if a.Manifest == "" || len(owners[name]) != 1 || registered[name+"\x00"+a.Manifest] {
			continue
		}
		registered[name+"\x00"+a.Manifest] = true
		if svc, err := g.store.GetServiceNodeByFilePath(domainKey, a.Manifest); err == nil && svc != nil {
			g.registerNodeAlias(svc.NodeID, a.Name, "dns")
		}
	}
}

// injectChannelBindings turns channel bindings declared in configuration into
// produces/consumes facts of the config file that holds them: Spring Cloud
// Stream's spring.cloud.stream.bindings.<fn>-in-0.destination consumes,
// <fn>-out-0.destination produces. The binding is the integration; no call in
// the code names the channel.
func (g *Graph) injectChannelBindings(files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	for _, e := range g.domainConfig.Entries {
		if e.Channel == "" || e.File == "" {
			continue
		}
		key := strings.ToLower(e.Key)
		kind := ""
		switch {
		case strings.HasPrefix(key, "declare:"):
			kind = "declares_channel" // terraform / CDK declarations (scan/config_declared.go)
		case strings.HasPrefix(key, "connect.source:"):
			kind = "produces" // Kafka Connect source connector topics
		case strings.HasPrefix(key, "connect.sink:"):
			kind = "consumes" // Kafka Connect sink connector topics
		case strings.Contains(key, ".bindings.") && strings.HasSuffix(key, ".destination") && strings.Contains(key, "-in-"):
			kind = "consumes"
		case strings.Contains(key, ".bindings.") && strings.HasSuffix(key, ".destination") && strings.Contains(key, "-out-"):
			kind = "produces"
		default:
			continue
		}
		k := e.File + "\x00" + kind + "\x00" + e.Channel
		if seen[k] {
			continue
		}
		seen[k] = true
		src, ok := g.readSourceForConfig(e.File)
		if !ok {
			continue
		}
		needle, evText := e.Channel, ""
		if strings.HasPrefix(key, "connect.source:") {
			needle = e.Key[len("connect.source:"):] // the table entry: the topic is prefix + table
			evText = needle
		}
		line := 0
		for n, l := range strings.Split(src, "\n") {
			if strings.Contains(l, needle) && (kind == "declares_channel" || strings.HasPrefix(key, "connect.") || strings.Contains(strings.ToLower(l), "destination")) {
				line = n + 1
				break
			}
		}
		if line == 0 {
			continue
		}
		i, ok := idx[e.File]
		if !ok {
			files = append(files, fileFacts{filePath: e.File})
			i = len(files) - 1
			idx[e.File] = i
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: kind, To: e.Channel, FromType: "service", Transport: "kafka", EvidenceText: evText,
			Origin: configUseOrigin, Line: line, Text: e.Channel, Confidence: 1.0,
			Note: "configured binding " + e.Key,
		})
	}
	return g.injectRuleChannels(files, idx, seen)
}

// injectRuleChannels turns the channel facts of the project's scan
// configuration into facts of the files that hold them. The rule is the
// recognition; nothing else names the channel to the model.
func (g *Graph) injectRuleChannels(files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	g.noteSkippedSources()
	if g.domainConfig == nil {
		return files
	}
	for _, rc := range g.domainConfig.RuleChannels {
		kind := map[string]string{"produce": "produces", "consume": "consumes", "declare": "declares_channel"}[rc.Side]
		if kind == "" || rc.File == "" || rc.Name == "" {
			continue
		}
		k := rc.File + "\x00" + kind + "\x00" + rc.Name + "\x00" + fmt.Sprint(rc.Line)
		if seen[k] {
			continue
		}
		seen[k] = true
		i, ok := idx[rc.File]
		if !ok {
			files = append(files, fileFacts{filePath: rc.File})
			i = len(files) - 1
			idx[rc.File] = i
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: kind, To: rc.Name, FromType: "service", Transport: rc.Transport, Text: rc.Text, EvidenceText: rc.Text,
			Origin: configUseOrigin, Line: rc.Line, Confidence: 1.0,
			Note: "scan-config rule " + rc.Rule + " (" + rc.Source + ")",
		})
	}
	return files
}

// isFunctionNameTarget says a produces/consumes target is the name of a
// function the file calls (sendOrder, publishOrderCreated), not a channel: a
// lower-camel identifier that the source also writes as a call. Channels are
// names in strings; PascalCase message types (MediatR commands) are kept.
func (g *Graph) isFunctionNameTarget(filePath, to string) bool {
	t := strings.TrimSpace(to)
	if t == "" || !isLowerCamelIdent(t) {
		return false
	}
	src, ok := g.readSourceForConfig(filePath)
	if !ok {
		return false
	}
	return strings.Contains(src, t+"(") || strings.Contains(src, t+" (")
}

// isCodeEntityNameTarget reports whether a produces/consumes target names a
// class or file of this domain rather than a channel: `battle-result.producer`
// is the producer, `BattleResultProducer` its class — neither is what it
// publishes to. Only class-shaped names (a dot or an upper-case letter) are
// checked, so a channel that happens to share a plain lower-case word with a
// component ("orders") is still a channel.
func (g *Graph) isCodeEntityNameTarget(domainKey, to string) bool {
	t := strings.TrimSpace(to)
	if t == "" {
		return false
	}
	if !isPlausibleChannelName(t) {
		return true // not a channel at all: treated like a class name — unresolved, no topic
	}
	if !(strings.Contains(t, ".") || strings.ToLower(t) != t) {
		return false
	}
	n := g.findNodeByNameInDomain(domainKey, t)
	return n != nil && n.Layer == "code" && n.FilePath != "" && n.Status == "active"
}

// isPlausibleChannelName rejects what no broker would accept as a channel
// name: markup, whitespace, shell text, anything over 120 characters. A
// model that read an HTML response or a deploy command as a "topic" (resto:
// `<!doctype html>…`, `release_command:prisma migrate deploy`) must not mint
// a node for it.
func isPlausibleChannelName(name string) bool {
	if len(name) > 120 || strings.ContainsAny(name, "<>\n\t\"'`") || strings.Contains(name, " ") {
		return false
	}
	return true
}

func isLowerCamelIdent(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	upper := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return upper
}

func channelEvidence(fact Fact, rawTo string) string {
	if fact.EvidenceText != "" {
		return fact.EvidenceText
	}
	return evidenceSubstring(rawTo, fact.To)
}

// bareIdentifierRe matches a name that could be a function or variable.
var bareIdentifierRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildFilePackageImports lists what a file imports from outside the
// repository: each named symbol and the package's own stem.
func buildFilePackageImports(facts []Fact) map[string]bool {
	var m map[string]bool
	for _, f := range facts {
		if f.Kind != "import" || f.To == "" || strings.HasPrefix(f.To, ".") || strings.HasPrefix(f.To, "/") {
			continue
		}
		if m == nil {
			m = map[string]bool{}
		}
		for _, sym := range f.Symbols {
			m[sym] = true
		}
		if stem := inferNameFromImport(f.To); stem != "" {
			m[stem] = true
		}
	}
	return m
}

// peerNameResolves reports whether a name is something the graph or the
// configuration knows as a network peer: a service node of the domain, an
// alias of a service, an infra node, a host of the config table or a scan.yaml
// alias. A node an earlier fact minted for the name is not on the list: a name
// would vouch for itself on the next scan.
func (g *Graph) peerNameResolves(domainKey, name string) bool {
	if n, _ := g.store.GetNodeByKey(canonicalNodeKey("service:service:" + domainKey + ":" + normalizePackageName(name))); n != nil && n.Status != "deleted" && n.Status != "stale" {
		return true
	}
	if g.ownServiceByName(domainKey, name) != nil {
		return true
	}
	if aliases, err := g.store.ListAliasesByNormalizedAnyKind(strings.ToLower(name)); err == nil {
		for _, a := range aliases {
			if n, err := g.store.GetNodeByID(a.NodeID); err == nil && n.Layer == "service" && n.NodeType != "external_system" {
				return true
			}
		}
	}
	if n, err := g.infraNodeByName(domainKey, name); err == nil && n != nil {
		return true
	}
	if c := g.domainConfig; c != nil {
		for _, e := range c.Entries {
			if e.Host != "" && strings.EqualFold(e.Host, name) {
				return true
			}
		}
		for _, a := range c.Aliases {
			if strings.EqualFold(a.Host, name) || strings.EqualFold(a.Service, name) {
				return true
			}
		}
	}
	return false
}

// peerKnowledge gathers what networkPeer may ask about the file being resolved.
func (g *Graph) peerKnowledge(domainKey, filePath string) peerKnowledge {
	rel := map[string]bool{}
	for sym := range g.currentFileImportMap {
		rel[sym] = true
	}
	for _, spec := range g.currentFileImportSpecs {
		if !strings.HasPrefix(spec, ".") {
			continue
		}
		stem := path.Base(spec)
		rel[stem] = true
		rel[strings.TrimSuffix(stem, path.Ext(stem))] = true
	}
	src, _ := g.readSourceForConfig(filePath)
	return peerKnowledge{
		resolves: func(name string) bool { return g.peerNameResolves(domainKey, name) },
		configSymbol: func(sym string) bool {
			if g.domainConfig == nil || sym == "" {
				return false
			}
			_, ok := g.domainConfig.lookup(filePath, sym)
			return ok
		},
		file: peerFile{source: src, relImports: rel, pkgImports: g.currentFilePkgImports},
	}
}

// infraNodeByName returns the active infra-layer node of the domain with this
// name (case-insensitive), if any. The infra nodes are listed once per resolve.
func (g *Graph) infraNodeByName(domainKey, name string) (*store.NodeRow, error) {
	if !g.infraLoaded {
		nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "infra", Status: "active"})
		if err != nil {
			return nil, fmt.Errorf("list infra nodes: %w", err)
		}
		g.infraNodes, g.infraLoaded = nodes, true
	}
	for i := range g.infraNodes {
		if strings.EqualFold(g.infraNodes[i].Name, name) {
			n := g.infraNodes[i]
			return &n, nil
		}
	}
	return nil, nil
}

// reconcileFactNodes settles, once the facts are in, the nodes they named
// through the ensure-node path.
//
// Retire: a node the model's fact invented — no file of its own, only the
// resolver's creation row under it, every incoming edge rejected by the
// verifier, nothing else active touching it — goes through the store.
//
// Revive: a node an earlier resolve retired that these facts name again, and
// that now has an active edge whose evidence was not rejected, is real after
// all: its creation evidence is restored and it is active again.
func (g *Graph) reconcileFactNodes(domainKey string, revisionID int64) error {
	ids := make([]int64, 0, len(g.ensuredNodeIDs))
	for id := range g.ensuredNodeIDs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		n, err := g.store.GetNodeByID(id)
		if err != nil || n.DomainKey != domainKey {
			continue
		}
		in, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: id})
		if err != nil {
			return err
		}
		out, err := g.store.ListEdges(store.EdgeFilter{FromNodeID: id})
		if err != nil {
			return err
		}
		live := false // an active edge, in or out, that the verifier did not reject and evidence still stands behind
		for _, e := range append(append([]store.EdgeRow{}, in...), out...) {
			if !e.Active || edgeEvidenceAllRejected(g.store, e.EdgeID) {
				continue
			}
			// the same test retireOrphanReferencedEntities makes, so the two never
			// retire and revive one node in turn
			ok, err := g.store.EdgeHasLiveEvidence(e.EdgeID)
			if err != nil {
				return err
			}
			if ok {
				live = true
				break
			}
		}
		switch n.Status {
		case "stale":
			if !live {
				continue
			}
			if err := g.addCreationEvidence(n.NodeKey, revisionID, n.Name, n.FilePath,
				"chronicle:resolve:ensure_node", "referenced_entity"); err != nil {
				return err
			}
			if err := g.store.SetNodeStatus(id, "active"); err != nil {
				return err
			}
		case "active":
			if live || n.FilePath != "" || len(in) == 0 {
				continue
			}
			evs, err := g.store.ListEvidenceByNode(id)
			if err != nil {
				return err
			}
			// Created by a model fact: a live ensure_node row and nothing
			// else positive. A node with no row at all was declared by the
			// manifest, the dependency pass or the structural pass.
			if strings.Contains(n.Metadata, "declared_by") {
				continue
			}
			hasEnsure, onlyEnsure := false, true
			for _, ev := range evs {
				if ev.EvidencePolarity != "" && ev.EvidencePolarity != "positive" {
					continue
				}
				if !store.IsObservationRow(ev) {
					continue // a certification label is not an observation
				}
				if ev.EvidenceStatus == "stale" || ev.EvidenceStatus == "superseded" || ev.EvidenceStatus == "invalidated" {
					continue
				}
				if ev.ExtractorID != "chronicle:resolve:ensure_node" {
					onlyEnsure = false
					break
				}
				hasEnsure = true
			}
			if !onlyEnsure || !hasEnsure {
				continue
			}
			allRejected := true
			for _, e := range in {
				if e.Active || !edgeEvidenceAllRejected(g.store, e.EdgeID) {
					allRejected = false
					break
				}
			}
			if !allRejected {
				continue
			}
			if _, err := g.store.RetireNode(id, revisionID); err != nil {
				return err
			}
		}
	}
	return nil
}

// edgeEvidenceAllRejected is true when the edge has evidence and every row of
// it was refuted by the verifier (rejected, or not found in the source).
func edgeEvidenceAllRejected(s *store.Store, edgeID int64) bool {
	evs, err := s.ListEvidenceByEdge(edgeID)
	if err != nil || len(evs) == 0 {
		return false
	}
	observed := 0
	for _, ev := range evs {
		if !store.IsObservationRow(ev) {
			continue // a certification label is not an observation
		}
		observed++
		if !store.VerificationRefutes(ev.VerificationStatus) {
			return false
		}
	}
	return observed > 0
}

// retireStemImports turns off the edges that a file read again above still has
// into a node that left the plain key, unless that read stated them again (an
// import that names the extension keeps its edge): the extension-less import
// they came from now lands on the file that holds the plain key.
func (g *Graph) retireStemImports(displaced []displacedNode, importers map[string]bool, revisionID int64) {
	if len(displaced) == 0 || len(importers) == 0 {
		return
	}
	on := true
	for _, d := range displaced {
		edges, err := g.store.ListEdges(store.EdgeFilter{ToNodeID: d.id, Active: &on})
		if err != nil {
			continue
		}
		for _, e := range edges {
			if e.LastSeenRevisionID == revisionID {
				continue
			}
			from, err := g.store.GetNodeByID(e.FromNodeID)
			if err != nil || !importers[from.FilePath] {
				continue
			}
			g.noteEvidenceErr(g.store.DeactivateEdge(e.EdgeID, "extension-less import now resolves to the file that holds the plain key"))
		}
	}
}

// callEdgeMeta is the metadata of a CALLS_SERVICE edge written for a call whose
// host or path the value resolver left as a pattern.
func callEdgeMeta(t httpTarget) string {
	if t.hostPattern == "" && t.pathPattern == "" {
		return "{}"
	}
	m := map[string]any{}
	if t.hostPattern != "" {
		m["host_pattern"] = t.hostPattern
	}
	if t.pathPattern != "" {
		m["unmatched_calls"] = map[string]string{"path_pattern": t.pathPattern}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// lineHolds says the live code of the 1-based line holds text.
func (g *Graph) lineHolds(filePath string, line int, text string) bool {
	lf := g.liveFile(filePath)
	if lf == nil || line < 1 {
		return false
	}
	ls := strings.Split(string(lf.Masked()), "\n")
	return line <= len(ls) && strings.Contains(ls[line-1], text)
}

// addressSentBySink says a request sink of a code file of the domain sends to the host (spec W9 K11): the
// construction of a client from a configured address is a fact only when nothing sends through it.
func (g *Graph) addressSentBySink(domainKey, host, ctor string) (sent bool, by, code string) {
	if host == "" || ctor == "" {
		return false, "", ""
	}
	declRe := regexp.MustCompile(`\b` + lexicon.Alt(g.lex().DeclKeywords.Type) + `\s+` + regexp.QuoteMeta(ctor) + `\b`)
	// a type that lists the constructed name in its head (an implementation of a client interface registered in a container)
	implRe := regexp.MustCompile(`\b` + lexicon.Alt(g.lex().DeclKeywords.Type) + `\s+\w+[^\n{]*\b` + regexp.QuoteMeta(ctor) + `\b`)
	covered := g.coveredFiles(domainKey)
	anySink := ""
	for _, f := range sortedStringKeys(covered) {
		fs := g.callSites(f)
		if fs == nil || fs.f == nil {
			continue
		}
		decl := declRe.Match(fs.f.Src)
		if !decl && !implRe.Match(fs.f.Src) {
			continue // only a sink of the constructed type counts
		}
		for _, s := range g.allSites(f) {
			if s.Line <= 0 {
				continue
			}
			if decl && strings.Contains(s.Target(), host) {
				return true, f + ":" + itoa(s.Line), CodeCallBaseOnly
			}
			if anySink == "" {
				anySink = f + ":" + itoa(s.Line)
			}
		}
	}
	// the constructed type has a sink somewhere in the repository: the sink is the call, not the construction (spec W10 K11)
	if anySink != "" {
		return true, "the type has a sink at " + anySink, CodeCallCtorSink
	}
	return false, "", ""
}

// currentBlob is the git blob of a file in the tree the resolve reads: the commit the structural phase scans
// (its reader), else the working tree. A local edit is no content of the commit the evidence belongs to.
func (g *Graph) currentBlob(filePath string) (string, error) {
	if g.commitBlobs != nil && !filepath.IsAbs(filePath) {
		return g.treeBlob(filePath)
	}
	if g.channelSourceReader != nil && !filepath.IsAbs(filePath) {
		b, err := g.channelSourceReader(filePath)
		if err != nil {
			return "", err
		}
		return gitutil.BlobSHA(paths.GitDir(), b)
	}
	return gitutil.FileBlobSHA(ProjectRoot(), filePath)
}

// treeBlob is the git blob of a file in the tree the resolve reads: the commit the structural phase scans
// (its object ids, so no file body outside the batch is opened and a local edit is not the commit's content),
// else the working tree.
func (g *Graph) treeBlob(file string) (string, error) {
	if g.commitBlobs != nil && !filepath.IsAbs(file) {
		if b, ok := g.commitBlobs(file); ok && b != "" {
			return b, nil
		}
		return "", fmt.Errorf("%s is not in the commit", file)
	}
	return gitutil.FileBlobSHA(ProjectRoot(), file)
}
