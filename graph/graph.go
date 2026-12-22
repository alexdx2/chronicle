package graph

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/alexdx2/chronicle-core/validate"
	"github.com/alexdx2/chronicle-core/verify"
)

// Graph wraps the store with validation via the registry.
type Graph struct {
	store   *store.Store
	reg     *registry.Registry
	emitter EventEmitter

	// resolveInFlight guards ResolveExtractions per domain+revision: a resolve
	// can outlive the MCP client's tool timeout and agents retry while the
	// first run is still working — the retry must be rejected, not raced.
	// Pointer so the tx-scoped struct copies (g2 := *g) share the same guard.
	resolveInFlight *sync.Map

	// scanFileIndex is populated during ResolveExtractions for class-name → file_path lookup.
	scanFileIndex scanFileIndex
	// scannedPaths are the files the running resolve knows; webEntry caches the
	// repository's one web entry point (browser_calls.go).
	scannedPaths     []string
	webEntry         *store.NodeRow
	webEntryServices []store.NodeRow
	webEntryDomain   string
	// fileTypes is the per-resolve state of "one node per file, one rule for
	// its type" (file_node.go); nil outside a resolve.
	fileTypes *fileTypes

	// currentFileImportMap is set per-file during ResolveExtractions.
	// It maps each imported symbol to the resolved absolute file path derived from
	// the relative import specifier, allowing provides/parent resolution to consult
	// the module's own import declarations before falling back to class-name heuristics.
	// symbol → resolved file path (no extension, relative to module file dir)
	currentFileImportMap map[string]string
	// currentFilePkgImports holds the symbols (and package stems) the file
	// being resolved imports from outside the repository: a call that names
	// one of them reaches another package, not a local function.
	currentFilePkgImports map[string]bool
	// currentDomain is the domain ResolveExtractions is resolving.
	currentDomain string
	// currentFileImportSpecs are the import specifiers of the file being
	// resolved, as stated (channel classification matches them by package).
	currentFileImportSpecs []string
	// channelSourceReader, when set (the structural phase), reads a file's
	// source from the commit being scanned for channel classification.
	channelSourceReader func(path string) ([]byte, error)
	// importIndex is the import index of a resolve that has no config table (the structural phase): the files of
	// the commit it scans, so an aliased import names a file there as it does in a full scan.
	importIndex *CodeIndex
	// generatedScope says the scan scope in the project's manifest was written by the profile of this run, not
	// stated by the repository: it then excludes nothing the repository meant to exclude (see inDomainScope in routes.go).
	generatedScope bool
	// domainScope, when set (the structural phase), is the domain's scan scope: the evidence path repair closes the
	// legacy rows of a file the scope excludes without a reading. Nil: every file is in scope.
	domainScope func(path string) bool
	// commitBlobs, when set (the structural phase), gives the blob id a file has in the commit being scanned.
	commitBlobs func(path string) (string, bool)
	// verifyReader, when set (a refresh pinned to a commit), reads the file the evidence is verified against.
	verifyReader func(path string) ([]byte, error)
	// ensuredNodeIDs are the nodes the facts of this resolve named through the
	// ensure-node path; the end-of-resolve pass looks at them for rejected-only
	// support.
	ensuredNodeIDs map[int64]bool
	// infraNodes is the domain's active infra layer, listed once per resolve.
	infraNodes  []store.NodeRow
	infraLoaded bool

	// currentFilePath is the file whose facts are being resolved; it tells
	// path-or-package decisions (resolveClassNameTarget) which language the
	// name was written in.
	currentFilePath string
	// currentModel is the "<backend>:<model>" that wrote the facts of the file
	// being resolved; stampModel writes it into chronicle-scan evidence.
	currentModel string
	// fileModels maps a file of the open resolve to the model that read it.
	fileModels map[string]string

	// pendingExtEndpoints accumulates endpoint references from http_call facts
	// whose host stayed unresolved (external_system placeholder) during
	// ResolveExtractions. Evidence can't carry them — its dedup key collapses
	// multiple calls from one file. Materialized as status="external" endpoint
	// nodes in the post-pass if the target is still external after merging.
	pendingExtEndpoints []pendingExtEndpoint
	// ownDefaults are the defaults the code writes where it reads a name, found while the calls of
	// this resolve were read (W13b Amendment 2): bindings of origin "default". batchFiles are the
	// files this resolve read: the rows a default stated in another file keeps are carried over.
	ownDefaults map[string]EnvBinding
	// stmt are the defaults the statements of the repository's source files give (bindings_defaults.go), worked out
	// once for the config table stmtFor.
	stmt       *stmtResult
	stmtFor    *ConfigHosts
	batchFiles map[string]bool
	// pendingCalls holds the calls whose path no endpoint resolved so far;
	// linkPendingCalls settles them once the batch is resolved. servesCache
	// remembers, per file, whether it serves routes (one resolve).
	pendingCalls []pendingCall
	servesCache  map[string]bool
	// ownServices is the domain's active service nodes by flattened name for
	// the resolve in progress (nil = not loaded; a nil entry = two services
	// share the name). See ownServiceByName.
	ownServices       map[string]*store.NodeRow
	ownServicesDomain string

	// touchedEndpoints holds the keys of endpoint nodes the current resolve
	// batch created, referenced or linked; reconcileEndpointLocality settles
	// exactly these and clears the set.
	touchedEndpoints map[string]bool

	// domainOwnHosts is computed once at the start of ResolveExtractions
	// (before any fact is processed) from the domain's manifest-derived
	// "infra" and "service" nodes — the hosts the domain considers its own
	// network. isExternalHost consults it to decide whether an http_call
	// target is a same-domain peer or a genuine third-party boundary.
	// See isExternalHost for the full classification rule.
	domainOwnHosts map[string]bool

	// configHosts holds, per domain, the config key -> URL table the scan read
	// before extraction (SetConfigHosts); domainConfig is the current domain's
	// table while ResolveExtractions runs. See ConfigHosts.
	configHosts  map[string]*ConfigHosts
	domainConfig *ConfigHosts
	// precision collects what the precision pass dropped or renamed (see
	// PrecisionDrops); a pointer, because a resolve runs on a copy of the Graph.
	precision *precisionSink
	// ledger records every decision about a fact (ledger.go); a pointer, shared by the copies.
	ledger *Ledger
	// rc is the fact resolveOneFact is working on, for the ledger.
	rc *resolveCtx
	// srcCache holds the source files hostFromConfigSymbol read during one
	// ResolveExtractions, by repo-relative path.
	srcCache     map[string]string
	cappedNoted  map[string]bool // wrapper names whose capped callers are in the ledger
	skippedNoted bool            // the skipped-source rows of the domain are in the ledger
	// liveCache holds the lexical model (comments, strings) of the files the
	// call anchor read, for one resolve.
	liveCache map[string]*lexis.File
	// codeCache and valRes serve the value resolver (values.go): the full
	// lexical model of the files it follows, and the resolver of the domain.
	codeCache      map[string]*lexis.File
	mountFB        map[string]*lexis.File // files read with the fallback syntax for the mount facts of one resolve (routes_mounts_w12.go)
	mountFBOrder   []string
	mountFBBytes   int
	codeCacheOrder []string
	deadCache      map[string][]DeadRange
	anchorIdx      map[*lexis.File]*anchorIndex
	unreachedNoted map[string]bool
	codeCacheBytes int
	valRes         *Resolver
	// siteCache holds the request sinks of each file read this resolve (calls.go).
	siteCache map[string]*fileSites
	chCtx     *chanCtx // the evidence the channel claims are judged by (channels_w9.go)
	siteDone  bool
	// gqlUsePass: this resolve ran the pass that derives the calls of imported GraphQL operations; gqlExamined are the files it read.
	gqlUsePass  bool
	gqlIdx      *gqlIndex // the operation index of the resolve in progress (calls_match.go); nil outside it
	gqlExamined map[string]bool
	// gqlKeep are the examined files whose fields hang on an import this resolve could not name (no import
	// index): what an earlier resolve derived for them stands.
	gqlKeep     map[string]bool
	derived     map[string][]*CallSite
	resolveRole string          // the extraction role the resolve in progress is scoped to ("" = every row)
	baseServed  map[string]bool // file:line of a client base that some request sink uses
	coveredSet  map[string]bool
	valRetry    bool // classifyHTTPTargetRaw is re-reading a target the resolver rewrote

	// domainOwnPackages maps flattenName(package) → the canonical
	// service:service node key for every package THIS domain publishes:
	// the service nodes already in the graph plus every declares_service
	// fact in the batch being resolved. Computed once at the start of
	// ResolveExtractions because file order decides nothing here — a
	// monorepo's packages/ui/package.json is commonly resolved before
	// packages/tokens/package.json declares @okeep/tokens, and a
	// lookup-at-use-time would miss the sibling that has not been resolved
	// yet. The "dependency" fact handler consults it so an intra-repo
	// dependency lands on the sibling's real service node instead of
	// minting a code:provider twin beside it.
	domainOwnPackages map[string]string

	// det is non-nil only while a deterministic resolve is running
	// (ResolveOptions.Deterministic). It carries the evidence stamping, the
	// per-file evidence ids and the refused name lookups for that pass —
	// see resolve_deterministic.go. Nil means legacy behaviour everywhere.
	det *detResolve

	// evidenceErr records the first evidence-write failure on a void path
	// (ensureNodeID → ensureNode) during ResolveExtractions. Evidence writes
	// journal events; silently dropping a failure inside a tx that then
	// commits corrupts replay. resolveExtractionsInTx checks it before
	// returning so the transaction aborts instead.
	evidenceErr error
}

// noteEvidenceErr records the first evidence-write failure during a resolve pass.
func (g *Graph) noteEvidenceErr(err error) {
	if err != nil && g.evidenceErr == nil {
		g.evidenceErr = err
	}
}

// pendingExtEndpoint is one unresolved http_call endpoint reference.
type pendingExtEndpoint struct {
	FromNodeKey string
	FromNodeID  int64
	ToNodeKey   string // external_system placeholder the call targets
	Method      string
	Path        string
	// File is the file whose call this is. The endpoint edge the post-pass
	// writes is stated by that file: its row goes stale when the file is read
	// again and the edge is retired when the file no longer makes the call.
	File string
	// Line, Assertion and ExtractorID are the call site's: the row of the
	// endpoint edge repeats the row of the arrow to the host, with the record
	// of the call (host and path of one call stay together).
	Line        int
	Assertion   string
	ExtractorID string
	// Addressee is who the call is addressed to as the code writes it, and
	// RefPath the path the code writes (the key of the reference holds nothing
	// a binding's value says); Path keeps the configured base path in front,
	// for the metadata of the arrow (W13b).
	// Placeholder: the target is a service node of the domain whose status is
	// external (a service another repository runs, listed by a deployment
	// document), not an external_system node (W13b part 1d).
	Placeholder bool
	Addressee   string
	// HostName is the name of the system the arrow points at (the host of the
	// address, or the word made of the variable's name).
	HostName string
	RefPath  string
}

// defaultEvidenceConfidence returns the confidence for an evidence row.
// If the caller provided an explicit confidence, use it. Otherwise default to 0.95
// (high confidence — the evidence exists, it's the derivation that's uncertain).
func defaultEvidenceConfidence(explicit float64) float64 {
	if explicit > 0 {
		return explicit
	}
	return 0.95
}

// New creates a new Graph.
func New(s *store.Store, r *registry.Registry) *Graph {
	return &Graph{store: s, reg: r, emitter: noopEmitter{}, resolveInFlight: &sync.Map{}, precision: &precisionSink{}, ledger: NewLedger()}
}

// SetEventEmitter attaches a listener for scan events.
func (g *Graph) SetEventEmitter(e EventEmitter) {
	if e != nil {
		g.emitter = e
	}
}

// Store returns the underlying store.
func (g *Graph) Store() *store.Store {
	return g.store
}

// Registry returns the underlying registry.
func (g *Graph) Registry() *registry.Registry {
	return g.reg
}

// ResolveNodeKey resolves a name-or-key string to a node_key.
// Tries in order: exact key match → case-insensitive name search.
// Returns the node_key and an error if not found or ambiguous.
func (g *Graph) ResolveNodeKey(nameOrKey string) (string, error) {
	// Try exact key first.
	if _, err := g.store.GetNodeByKey(nameOrKey); err == nil {
		return nameOrKey, nil
	}

	// Search by name.
	nodes, err := g.store.SearchNodesByName(nameOrKey)
	if err != nil {
		return "", fmt.Errorf("ResolveNodeKey: %w", err)
	}
	if len(nodes) == 0 {
		return "", fmt.Errorf("ResolveNodeKey: no node found matching %q", nameOrKey)
	}
	if len(nodes) == 1 {
		return nodes[0].NodeKey, nil
	}
	// Multiple matches — prefer exact name match.
	for _, n := range nodes {
		if strings.EqualFold(n.Name, nameOrKey) {
			return n.NodeKey, nil
		}
	}
	// Ambiguous — return first with a helpful error listing options.
	var keys []string
	for _, n := range nodes[:min(len(nodes), 5)] {
		keys = append(keys, n.NodeKey+" ("+n.Name+")")
	}
	return "", fmt.Errorf("ResolveNodeKey: ambiguous — %d matches for %q: %s", len(nodes), nameOrKey, strings.Join(keys, ", "))
}

// UpsertNode validates the input and upserts a node into the store.
func (g *Graph) UpsertNode(input validate.NodeInput, revisionID int64) (int64, error) {
	vn, err := validate.ValidateNodeInput(input, g.reg)
	if err != nil {
		return 0, fmt.Errorf("UpsertNode: %w", err)
	}

	row := store.NodeRow{
		NodeKey:             vn.NodeKey,
		Layer:               vn.Layer,
		NodeType:            vn.NodeType,
		DomainKey:           vn.DomainKey,
		Name:                vn.Name,
		QualifiedName:       vn.QualifiedName,
		RepoName:            vn.RepoName,
		FilePath:            vn.FilePath,
		Lang:                vn.Lang,
		OwnerKey:            vn.OwnerKey,
		Environment:         vn.Environment,
		Visibility:          vn.Visibility,
		Status:              vn.Status,
		FirstSeenRevisionID: revisionID,
		LastSeenRevisionID:  revisionID,
		Confidence:          vn.Confidence,
		Metadata:            vn.Metadata,
	}
	id, err := g.store.UpsertNode(row)
	if err != nil {
		return 0, fmt.Errorf("UpsertNode: %w", err)
	}
	return id, nil
}

// UpsertEdge validates the input and upserts an edge into the store.
func (g *Graph) UpsertEdge(input validate.EdgeInput, revisionID int64) (int64, error) {
	ve, err := validate.ValidateEdgeInput(input, g.reg)
	if err != nil {
		return 0, fmt.Errorf("UpsertEdge: %w", err)
	}

	fromID, fromKey, err := g.resolveEdgeEndpoint(ve.FromNodeKey)
	if err != nil {
		return 0, fmt.Errorf("UpsertEdge: from_node_key %q: %w", ve.FromNodeKey, err)
	}
	toID, toKey, err := g.resolveEdgeEndpoint(ve.ToNodeKey)
	if err != nil {
		return 0, fmt.Errorf("UpsertEdge: to_node_key %q: %w", ve.ToNodeKey, err)
	}
	// The edge key must reference the keys the endpoints are actually stored
	// under, or the same logical edge imported twice creates two rows.
	if fromKey != ve.FromNodeKey || toKey != ve.ToNodeKey {
		ve.FromNodeKey, ve.ToNodeKey = fromKey, toKey
		if input.EdgeKey == "" {
			ve.EdgeKey = validate.BuildEdgeKey(fromKey, toKey, ve.EdgeType)
		}
	}

	confidence := ConfidenceFromDerivation(ve.DerivationKind)
	row := store.EdgeRow{
		EdgeKey:             ve.EdgeKey,
		FromNodeID:          fromID,
		ToNodeID:            toID,
		EdgeType:            ve.EdgeType,
		DerivationKind:      ve.DerivationKind,
		ContextKey:          ve.ContextKey,
		Active:              true,
		FirstSeenRevisionID: revisionID,
		LastSeenRevisionID:  revisionID,
		Confidence:          confidence,
		Freshness:           1.0,
		TrustScore:          confidence,
		Metadata:            ve.Metadata,
		DependencySource:    ve.DependencySource,
	}
	id, err := g.store.UpsertEdge(row)
	if err != nil {
		return 0, fmt.Errorf("UpsertEdge: %w", err)
	}
	return id, nil
}

// resolveEdgeEndpoint finds the node an edge endpoint refers to. Nodes exist
// in two key styles: validate-normalized (import path — kebab-case) and
// resolver-literal (scan path — e.g. dotted topic names). Try the key as
// given first (exact match wins), then its normalized form. Returns the id
// and the key the node is actually stored under.
func (g *Graph) resolveEdgeEndpoint(key string) (int64, string, error) {
	if id, err := g.store.GetNodeIDByKey(key); err == nil {
		return id, key, nil
	}
	norm, nerr := validate.NormalizeNodeKey(key)
	if nerr == nil && norm != key {
		if id, err := g.store.GetNodeIDByKey(norm); err == nil {
			return id, norm, nil
		}
	}
	// Preserve the original not-found error shape for the raw key.
	_, err := g.store.GetNodeIDByKey(key)
	return 0, "", err
}

// AddNodeEvidence validates the input and adds evidence for a node.
func (g *Graph) AddNodeEvidence(nodeKey string, input validate.EvidenceInput) (int64, error) {
	if input.SourceKind == CertifiedSourceKind {
		return 0, errCertifiedSourceKind
	}
	return g.addNodeEvidence(nodeKey, input)
}

func (g *Graph) addNodeEvidence(nodeKey string, input validate.EvidenceInput) (int64, error) {
	input.TargetKind = "node"
	if err := validate.ValidateEvidenceInput(input, g.reg); err != nil {
		return 0, fmt.Errorf("AddNodeEvidence: %w", err)
	}

	nodeID, err := g.store.GetNodeIDByKey(nodeKey)
	if err != nil {
		return 0, fmt.Errorf("AddNodeEvidence: %w", err)
	}

	confidence := defaultEvidenceConfidence(input.Confidence)
	metadata := input.Metadata
	if metadata == "" {
		metadata = "{}"
	}
	polarity := input.Polarity
	if polarity == "" {
		polarity = "positive"
	}

	// Verify assertion at creation time if possible
	verificationStatus := "unverified"
	verificationReason := ""
	if input.AssertionKind != "" && input.Assertion != "" && input.FilePath != "" {
		vResult := g.verifyAssertionAtCreation(input.FilePath, input.AssertionKind, input.Assertion)
		verificationStatus = vResult.status
		verificationReason = vResult.reason
		if vResult.status == "verified" && vResult.locator != nil {
			input.LineStart = vResult.locator.LineStart
			input.LineEnd = vResult.locator.LineEnd
		}
		if vResult.confidence > 0 {
			confidence = vResult.confidence
		}
	}

	row := store.EvidenceRow{
		TargetKind:          "node",
		NodeID:              nodeID,
		SourceKind:          input.SourceKind,
		RepoName:            input.RepoName,
		FilePath:            input.FilePath,
		LineStart:           input.LineStart,
		LineEnd:             input.LineEnd,
		ColumnStart:         input.ColumnStart,
		ColumnEnd:           input.ColumnEnd,
		Locator:             input.Locator,
		ExtractorID:         input.ExtractorID,
		ExtractorVersion:    input.ExtractorVersion,
		ASTRule:             input.ASTRule,
		SnippetHash:         input.SnippetHash,
		CommitSHA:           input.CommitSHA,
		Confidence:          confidence,
		EvidencePolarity:    polarity,
		ValidFromRevisionID: input.RevisionID,
		Assertion:           input.Assertion,
		AssertionKind:       input.AssertionKind,
		AssertionVersion:    input.AssertionVersion,
		VerificationStatus:  verificationStatus,
		VerificationReason:  verificationReason,
		Metadata:            g.stampModel(input.ExtractorID, metadata),
		BlobSHA:             g.blobForEvidenceFile(input.FilePath),
	}
	id, err := g.store.AddEvidence(row)
	if err != nil {
		return 0, fmt.Errorf("AddNodeEvidence: %w", err)
	}
	if err := g.RecalculateNodeTrust(nodeID); err != nil {
		return id, fmt.Errorf("AddNodeEvidence recalc: %w", err)
	}
	return id, nil
}

// AddEdgeEvidence validates the input and adds evidence for an edge.
func (g *Graph) AddEdgeEvidence(edgeKey string, input validate.EvidenceInput) (int64, error) {
	if input.SourceKind == CertifiedSourceKind {
		return 0, errCertifiedSourceKind
	}
	return g.addEdgeEvidence(edgeKey, input)
}

func (g *Graph) addEdgeEvidence(edgeKey string, input validate.EvidenceInput) (int64, error) {
	input.TargetKind = "edge"
	if err := validate.ValidateEvidenceInput(input, g.reg); err != nil {
		return 0, fmt.Errorf("AddEdgeEvidence: %w", err)
	}

	edge, err := g.store.GetEdgeByKey(edgeKey)
	if err != nil {
		return 0, fmt.Errorf("AddEdgeEvidence: %w", err)
	}

	confidence := defaultEvidenceConfidence(input.Confidence)
	metadata := input.Metadata
	if metadata == "" {
		metadata = "{}"
	}
	polarity := input.Polarity
	if polarity == "" {
		polarity = "positive"
	}

	// Verify assertion at creation time if possible
	verificationStatus := "unverified"
	verificationReason := ""
	if input.AssertionKind != "" && input.Assertion != "" && input.FilePath != "" {
		vResult := g.verifyAssertionAtCreation(input.FilePath, input.AssertionKind, input.Assertion)
		verificationStatus = vResult.status
		verificationReason = vResult.reason
		if vResult.status == "verified" && vResult.locator != nil {
			// Use verified locator instead of Claude's claimed location
			input.LineStart = vResult.locator.LineStart
			input.LineEnd = vResult.locator.LineEnd
		}
		if vResult.confidence > 0 {
			confidence = vResult.confidence
		}
	}

	row := store.EvidenceRow{
		TargetKind:          "edge",
		EdgeID:              edge.EdgeID,
		SourceKind:          input.SourceKind,
		RepoName:            input.RepoName,
		FilePath:            input.FilePath,
		LineStart:           input.LineStart,
		LineEnd:             input.LineEnd,
		ColumnStart:         input.ColumnStart,
		ColumnEnd:           input.ColumnEnd,
		Locator:             input.Locator,
		ExtractorID:         input.ExtractorID,
		ExtractorVersion:    input.ExtractorVersion,
		ASTRule:             input.ASTRule,
		SnippetHash:         input.SnippetHash,
		CommitSHA:           input.CommitSHA,
		Confidence:          confidence,
		EvidencePolarity:    polarity,
		ValidFromRevisionID: input.RevisionID,
		Assertion:           input.Assertion,
		AssertionKind:       input.AssertionKind,
		AssertionVersion:    input.AssertionVersion,
		VerificationStatus:  verificationStatus,
		VerificationReason:  verificationReason,
		Metadata:            g.stampModel(input.ExtractorID, metadata),
		BlobSHA:             g.blobForEvidenceFile(input.FilePath),
	}
	id, err := g.store.AddEvidence(row)
	if err != nil {
		return 0, fmt.Errorf("AddEdgeEvidence: %w", err)
	}
	if verificationStatus == "rejected" {
		// the fact's evidence is not in the file: its edge stays inactive
		g.noteResolve(OutcomeDropped, CodeEvidenceRejected, edgeKey+": "+verificationReason)
	}
	if err := g.RecalculateEdgeTrust(edge.EdgeID); err != nil {
		return id, fmt.Errorf("AddEdgeEvidence recalc: %w", err)
	}
	return id, nil
}

// creationVerifyResult holds the result of verifying an assertion at evidence creation time.
type creationVerifyResult struct {
	status     string // "verified", "unverified", "unsupported", "rejected"
	reason     string
	confidence float64
	locator    *verify.Locator
}

// verifyAssertionAtCreation checks an assertion against the actual file content
// at the time evidence is being created. This catches Claude hallucinations early.
func (g *Graph) verifyAssertionAtCreation(filePath, assertionKind, assertion string) creationVerifyResult {
	if assertionKind == "" || assertion == "" || assertion == "{}" {
		return creationVerifyResult{status: "unverified", reason: "no assertion to verify"}
	}

	// Evidence paths are repository-relative; the project root, not the
	// process cwd, says which tree they are in (a fleet build reads a worktree).
	var content []byte
	var err error
	if g.channelSourceReader != nil && !filepath.IsAbs(filePath) {
		// the structural phase reads the commit it scans: the evidence of a fact of that commit is verified
		// against that commit's bytes, not against a working tree that may hold a local edit
		content, err = g.channelSourceReader(filePath)
	} else {
		if !filepath.IsAbs(filePath) {
			filePath = filepath.Join(ProjectRoot(), filePath)
		}
		content, err = os.ReadFile(filePath)
	}
	if err != nil {
		// File not readable — can't verify, but don't reject
		if verify.IsEndpointPathAssertion(assertionKind, json.RawMessage(assertion)) ||
			verify.IsChannelNameAssertion(assertionKind, json.RawMessage(assertion)) {
			return creationVerifyResult{status: "unsupported", reason: "file not readable: " + err.Error()}
		}
		return creationVerifyResult{status: "unverified", reason: "file not readable: " + err.Error()}
	}

	reg := verify.DefaultRegistry()
	result, err := reg.Verify(assertionKind, content, json.RawMessage(assertion), nil)
	if err != nil {
		return creationVerifyResult{status: "unverified", reason: "verifier error: " + err.Error()}
	}
	if result.SuggestedAction == verify.KeepAsserted {
		return creationVerifyResult{status: result.Status, reason: result.Reason}
	}

	switch result.Status {
	case "valid":
		return creationVerifyResult{
			status:     "verified",
			reason:     "verified at creation",
			confidence: result.Confidence,
			locator:    result.NewLocator,
		}
	case "missing":
		// Claude claimed something that doesn't exist — store but mark as rejected
		return creationVerifyResult{
			status:     "rejected",
			reason:     "assertion not found in file: " + result.Reason,
			confidence: 0.1,
		}
	case "unverified":
		return creationVerifyResult{status: "unverified", reason: result.Reason}
	case "ambiguous":
		return creationVerifyResult{
			status: "unverified",
			reason: "ambiguous match: " + result.Reason,
		}
	default: // "unsupported"
		return creationVerifyResult{
			status: "unverified",
			reason: "no verifier for " + assertionKind,
		}
	}
}

// SetGeneratedScope marks the project's manifest as written by this run's profile (a snapshot build of a
// repository with no committed manifest). A route the engine composed in a file such a scope dropped is still
// added (W9-ADD-OUT-OF-SCOPE); only a manifest exclude the repository states itself withholds it.
func (g *Graph) SetGeneratedScope(generated bool) { g.generatedScope = generated }

// SetConfigHosts installs the config table of a domain; the resolver uses it to
// give a host to http calls whose target is only a symbol or a path.
func (g *Graph) SetConfigHosts(domainKey string, t *ConfigHosts) {
	if g.configHosts == nil {
		g.configHosts = map[string]*ConfigHosts{}
	}
	g.configHosts[domainKey] = t
}
