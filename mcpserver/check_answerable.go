package mcpserver

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/extract/rules"
	"github.com/alexdx2/chronicle-core/freshness"
	"github.com/alexdx2/chronicle-core/gitutil"
	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// AnswerabilityCounts tracks certification lifecycle counts in a domain.
type AnswerabilityCounts struct {
	TotalNodes  int `json:"total_nodes"`
	Certified   int `json:"certified"`
	Verified    int `json:"verified"`
	Draft       int `json:"draft"`
	Rejected    int `json:"rejected"`
	StaleNodes  int `json:"stale_nodes"`
	ActiveEdges int `json:"active_edges"`
}

// AnswerabilityResult summarizes whether a domain or target is complete and
// fresh enough to answer downstream queries without silent blind spots.
type AnswerabilityResult struct {
	// Answerable is true only when Status is "answerable": no reason against
	// the graph was found. "partial" and "unanswerable" are both false.
	Answerable bool   `json:"answerable"`
	Status     string `json:"status"` // answerable | partial | unanswerable
	// CompletenessScore is the share of in-scope nodes that are neither stale
	// nor missing evidence (0..1). It describes node evidence only: freshness,
	// scan state and failed files appear in Reasons and decide Status. Nil
	// means there are no live nodes or the evidence coverage could not be read.
	CompletenessScore   *float64              `json:"completeness_score"`
	Domain              string                `json:"domain,omitempty"`
	Target              string                `json:"target,omitempty"`
	TargetKey           string                `json:"target_key,omitempty"`
	TargetFound         bool                  `json:"target_found,omitempty"`
	TargetCertification string                `json:"target_certification,omitempty"`
	Reasons             []string              `json:"reasons,omitempty"`
	Freshness           *freshness.Report     `json:"freshness,omitempty"`
	EvidenceCoverage    *store.CoverageReport `json:"evidence_coverage,omitempty"`
	Counts              AnswerabilityCounts   `json:"counts"`
	// Scope names what the reasons were limited to: "all domains",
	// "domain <key>" or "target <key>".
	Scope string `json:"scope,omitempty"`

	requireFailed bool
}

func checkAnswerableTool() mcp.Tool {
	return mcp.NewTool("chronicle_check_answerable",
		mcp.WithDescription("Preflight gate before graph traversal. Reports whether the graph can be trusted to answer for a domain or a target, and lists every reason it found. Scope: with target, only what can affect an answer about that target counts (the target itself: found, active, observed, not rejected; the files behind it and its direct edges: stale, failed, unread, changed since the scan; the scan state of its domain), so an unrelated stale file elsewhere does not downgrade it; with domain, that domain only; with neither, every domain. Retired and inactive nodes and edges are in no reason and no count. Freshness statuses structured and verified are not reasons by themselves; stale, diverged and empty are (without a target). A tracked file that backs the scope and is modified in the working tree since the graph read it is a reason, and so is a git failure. Other reasons: scan runs that did not finish, unresolved extractions, evidence gaps (certification labels are not evidence), target resolution. answerable is true only when status is 'answerable'. Certification ('certified') is a label a human put on a fact, not proof."),
		mcp.WithString("domain", mcp.Description("Optional domain key to check (defaults to all active domains in the store)")),
		mcp.WithString("target", mcp.Description("Optional node_key or search name to check target availability and certification status")),
		mcp.WithBoolean("require_certified", mcp.Description("When true, targets/domains without a live certification are not answerable")),
	)
}

// checkAnswerableHandler serves chronicle_check_answerable. repoDir is the
// directory git freshness is measured in; empty means the server's own
// (serverRepoDir), the same fallback FreshnessReportForDomain uses. The tool
// takes no directory argument: the value would be handed to git.
func checkAnswerableHandler(g *graph.Graph, repoDir string) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		domain := strings.TrimSpace(strParam(args, "domain"))
		target := strings.TrimSpace(strParam(args, "target"))
		requireCert := boolParam(args, "require_certified")
		res, err := EvaluateAnswerability(g, domain, target, requireCert, repoDir)
		if err != nil {
			return errorResult(err), nil
		}
		return jsonResult(res), nil
	}
}

// freshnessVerdict is the decision for one freshness status. Every status
// freshness.Compute can return has an entry; a status missing from the table is
// a reason (fail closed).
type freshnessVerdict struct {
	// Reason: with no target to narrow the question, the status alone makes the
	// domain a partial answer.
	Reason bool
	// Why is the reason text when Reason is set.
	Why string
	// Why this verdict, for the reader of the table.
	Note string
}

// freshnessVerdicts decides each status explicitly.
//
//	empty       no completed scan: nothing to answer from            -> reason
//	fresh       scanned at HEAD                                      -> ok
//	structured  scan behind HEAD, deterministic phase completed at
//	            HEAD: imports, routes and models are today's         -> ok
//	verified    scan behind HEAD, evidence refreshed at HEAD         -> ok
//	stale       behind HEAD, not refreshed                           -> reason
//	diverged    scanned commit is not an ancestor of HEAD            -> reason
//
// "ok" means the status is no reason by itself. What can still make an answer
// partial under it (a stale evidence row, a failed or unread file, a file
// modified in the working tree) is checked separately.
var freshnessVerdicts = map[string]freshnessVerdict{
	freshness.StatusEmpty:      {Reason: true, Why: "repository has no completed scan", Note: "nothing scanned"},
	freshness.StatusFresh:      {Note: "scanned at HEAD"},
	freshness.StatusStructured: {Note: "behind HEAD, deterministic phase completed at HEAD"},
	freshness.StatusVerified:   {Note: "behind HEAD, evidence refreshed at HEAD"},
	freshness.StatusStale:      {Reason: true, Why: "graph is stale relative to git HEAD", Note: "behind HEAD, not refreshed"},
	freshness.StatusDiverged:   {Reason: true, Why: "graph is diverged relative to git HEAD", Note: "scanned commit is not on this branch"},
}

// maxNamedFiles bounds the file names quoted in one reason.
const maxNamedFiles = 5

func nameFiles(files []string) string {
	sort.Strings(files)
	if len(files) > maxNamedFiles {
		return strings.Join(files[:maxNamedFiles], ", ") + fmt.Sprintf(" and %d more", len(files)-maxNamedFiles)
	}
	return strings.Join(files, ", ")
}

// answerEval carries one evaluation: the store, the repo dir git is asked in,
// and the git answers, each asked at most once.
type answerEval struct {
	g       *graph.Graph
	st      *store.Store
	repoDir string
	out     *AnswerabilityResult

	dirtyDone  bool
	dirty      map[string]bool
	dirtyErr   error
	sinceDone  map[string]bool // scanned sha -> done
	sinceFiles map[string]map[string]bool
	sinceErrs  map[string]error
	coverage   map[string]map[string]map[string]bool // domain -> path -> recorded blobs
}

// dirtyFiles are the tracked files whose content in the working tree or index
// differs from HEAD (git diff --name-only HEAD), relative to repoDir.
func (e *answerEval) dirtyFiles() (map[string]bool, error) {
	if !e.dirtyDone {
		e.dirtyDone = true
		e.dirty, e.dirtyErr = gitFileSet(e.repoDir, "diff", "--name-only", "--relative", "-z", "HEAD")
	}
	return e.dirty, e.dirtyErr
}

// changedSince are the files that differ between a scanned commit and HEAD.
func (e *answerEval) changedSince(sha string) (map[string]bool, error) {
	if e.sinceDone == nil {
		e.sinceDone, e.sinceFiles, e.sinceErrs = map[string]bool{}, map[string]map[string]bool{}, map[string]error{}
	}
	if !e.sinceDone[sha] {
		e.sinceDone[sha] = true
		e.sinceFiles[sha], e.sinceErrs[sha] = gitFileSet(e.repoDir, "diff", "--name-only", "--relative", "-z", sha, "HEAD")
	}
	return e.sinceFiles[sha], e.sinceErrs[sha]
}

func gitFileSet(repoDir string, args ...string) (map[string]bool, error) {
	out, err := gitutil.RunRaw(repoDir, args...)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, f := range strings.Split(out, "\x00") {
		if f != "" {
			set[f] = true
		}
	}
	return set, nil
}

// recordedBlobs are the blobs the graph recorded for a file in a domain: what
// each extractor read (file_coverage). A file whose current content is one of
// them was read as it stands now, whatever git says about its commit.
func (e *answerEval) recordedBlobs(domain, path string) map[string]bool {
	if e.coverage == nil {
		e.coverage = map[string]map[string]map[string]bool{}
	}
	byPath, ok := e.coverage[domain]
	if !ok {
		byPath = map[string]map[string]bool{}
		if rows, err := e.st.ListCoverage(domain); err == nil {
			for _, r := range rows {
				if byPath[r.FilePath] == nil {
					byPath[r.FilePath] = map[string]bool{}
				}
				if r.BlobSHA != "" {
					byPath[r.FilePath][r.BlobSHA] = true
				}
				if r.FileBlobSHA != "" {
					byPath[r.FilePath][r.FileBlobSHA] = true
				}
			}
		}
		e.coverage[domain] = byPath
	}
	return byPath[path]
}

// readAsItStands reports whether the file's current content is one the graph
// recorded reading (among blobs, or the file_coverage of the domain).
func (e *answerEval) readAsItStands(domain, path string, extra map[string]bool) bool {
	cur, err := gitutil.FileBlobSHA(e.repoDir, path)
	if err != nil {
		return false // gone or unreadable: not as it was read
	}
	return extra[cur] || e.recordedBlobs(domain, path)[cur]
}

// EvaluateAnswerability assesses whether g is ready to answer queries for
// domain/target. repoDir "" means the server's repo dir. Fail closed: any
// check that errors becomes a reason, and Answerable is true only when no
// reason was found.
//
// Scope decides what can be a reason:
//   - target given: only what can affect an answer about that target: the
//     target itself (found, active, observed, not rejected), the files that back
//     it and its direct edges (stale, failed, unread, changed since the scan,
//     modified in the working tree), and the scan state of its domain.
//   - no target, domain given: that domain only.
//   - neither: every domain with live nodes.
//
// Retired and inactive nodes and edges are in no reason and no denominator.
func EvaluateAnswerability(g *graph.Graph, domain, target string, requireCertified bool, repoDir string) (*AnswerabilityResult, error) {
	out := &AnswerabilityResult{Domain: domain, Target: target}
	if repoDir == "" {
		repoDir = serverRepoDir()
	}
	if abs, err := filepath.Abs(repoDir); err == nil {
		repoDir = abs
	}
	e := &answerEval{g: g, st: g.Store(), repoDir: repoDir, out: out}

	if target != "" {
		key, rerr := resolveKey(g, target)
		if rerr == nil {
			if tn, terr := e.st.GetNodeByKey(key); terr == nil && tn != nil {
				return e.evaluateTarget(tn, domain, requireCertified)
			}
		}
		// Not in this graph: answer for the scope it would have been asked in,
		// and say the target is missing (a federation drops this one reason and
		// keeps the rest).
		if err := e.evaluateDomains(domain, false); err != nil {
			return nil, err
		}
		out.TargetFound = false
		out.Status = "unanswerable"
		out.Answerable = false
		out.Reasons = append(out.Reasons, "target could not be resolved: "+target)
		return out, nil
	}
	out.Scope = "all domains"
	if domain != "" {
		out.Scope = "domain " + domain
	}
	if err := e.evaluateDomains(domain, requireCertified); err != nil {
		return nil, err
	}
	e.finish(false)
	return out, nil
}

// scopeNodes lists the nodes that are in any denominator for a domain filter
// ("" = all): active ones, and stale ones that are not retired. It also fills
// the counts, and returns the domains they live in.
func (e *answerEval) scopeNodes(domain string) (live []store.NodeRow, domains []string, err error) {
	nodes, err := e.st.ListNodes(store.NodeFilter{Domain: domain})
	if err != nil {
		return nil, nil, err
	}
	retired := map[string]map[int64]bool{}
	retiredOf := func(d string) map[int64]bool {
		if r, ok := retired[d]; ok {
			return r
		}
		r, rerr := e.st.RetiredNodeIDs(d)
		if rerr != nil {
			e.out.Reasons = append(e.out.Reasons, fmt.Sprintf("retired nodes of domain %s could not be read: %v", d, rerr))
			r = map[int64]bool{}
		}
		retired[d] = r
		return r
	}
	seen := map[string]bool{}
	for _, n := range nodes {
		switch n.Status {
		case "deleted":
			evs, _ := e.st.ListEvidenceByNode(n.NodeID)
			if graph.ComputeCertificationStatus(evs) == "rejected" {
				e.out.Counts.Rejected++
			}
			continue
		case "active":
		case "stale":
			if retiredOf(n.DomainKey)[n.NodeID] {
				continue // retired: no longer in the code
			}
			e.out.Counts.StaleNodes++
		default:
			continue // external boundary nodes and any other status are not ours to answer for
		}
		live = append(live, n)
		if n.DomainKey != "" && !seen[n.DomainKey] {
			seen[n.DomainKey] = true
			domains = append(domains, n.DomainKey)
		}
		e.out.Counts.TotalNodes++
		evs, _ := e.st.ListEvidenceByNode(n.NodeID)
		switch graph.ComputeCertificationStatus(evs) {
		case "certified":
			e.out.Counts.Certified++
		case "verified":
			e.out.Counts.Verified++
		case "rejected":
			e.out.Counts.Rejected++
		default: // draft, certified_stale
			e.out.Counts.Draft++
		}
	}
	sort.Strings(domains)
	return live, domains, nil
}

// countActiveEdges counts the active edges whose source node lives in one of
// the domains (an edge belongs to its source node's domain).
func (e *answerEval) countActiveEdges(domains []string) {
	in := map[string]bool{}
	for _, d := range domains {
		in[d] = true
	}
	active := true
	edges, err := e.st.ListEdges(store.EdgeFilter{Active: &active})
	if err != nil {
		e.out.Reasons = append(e.out.Reasons, "edges could not be read: "+err.Error())
		return
	}
	for _, ed := range edges {
		if in[store.DomainFromNodeKey(ed.FromNodeKey)] {
			e.out.Counts.ActiveEdges++
		}
	}
}

// evaluateDomains judges the domains of a domain filter ("" = all) as a whole.
func (e *answerEval) evaluateDomains(domain string, requireCertified bool) error {
	out, st := e.out, e.st
	_, domains, err := e.scopeNodes(domain)
	if err != nil {
		return err
	}
	if domain != "" && len(domains) == 0 {
		domains = []string{domain}
	}
	e.countActiveEdges(domains)

	if out.Counts.TotalNodes == 0 {
		out.Status = "unanswerable"
		out.Reasons = append(out.Reasons, "graph has no active nodes for requested scope")
		return nil
	}
	label := func(d, msg string) string {
		if len(domains) > 1 && d != "" {
			return "domain " + d + ": " + msg
		}
		return msg
	}

	coverageKnown := len(domains) > 0
	for _, d := range domains {
		if cov, cerr := st.EvidenceCoverageReport(d); cerr != nil {
			coverageKnown = false
			out.Reasons = append(out.Reasons, label(d, "evidence coverage could not be read: "+cerr.Error()))
		} else {
			if out.EvidenceCoverage == nil {
				out.EvidenceCoverage = &store.CoverageReport{}
			}
			out.EvidenceCoverage.NodesWithoutEvidence += cov.NodesWithoutEvidence
			out.EvidenceCoverage.EdgesWithoutEvidence += cov.EdgesWithoutEvidence
			out.EvidenceCoverage.IncompleteEvidence += cov.IncompleteEvidence
			if cov.NodesWithoutEvidence > 0 {
				out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d active nodes have no observation evidence", cov.NodesWithoutEvidence)))
			}
			if cov.EdgesWithoutEvidence > 0 {
				out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d active edges have no observation evidence", cov.EdgesWithoutEvidence)))
			}
			if cov.IncompleteEvidence > 0 {
				out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d evidence rows lack required fields", cov.IncompleteEvidence)))
			}
		}

		rep, ferr := FreshnessReportForDomain(e.g, e.repoDir, d)
		switch {
		case ferr != nil:
			out.Reasons = append(out.Reasons, label(d, "freshness could not be determined: "+ferr.Error()))
		case rep == nil:
			out.Reasons = append(out.Reasons, label(d, "freshness could not be determined"))
		default:
			if out.Freshness == nil {
				out.Freshness = rep
			}
			v, known := freshnessVerdicts[rep.Status]
			switch {
			case !known:
				out.Reasons = append(out.Reasons, label(d, "freshness status "+rep.Status+" is not one this check knows"))
			case v.Reason:
				out.Reasons = append(out.Reasons, label(d, v.Why))
			}
			if rep.Structured != nil {
				if rep.Structured.Failed > 0 {
					out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d files failed structural extraction", rep.Structured.Failed)))
				}
				if rep.Structured.Unread > 0 {
					out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d files were never read", rep.Structured.Unread)))
				}
				if rep.Structured.OldRules > 0 {
					out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d files await re-extraction under current rules", rep.Structured.OldRules)))
				}
			}
			if n, nerr := st.CountStaleEvidenceOfLiveFacts(d); nerr != nil {
				out.Reasons = append(out.Reasons, label(d, "stale evidence could not be counted: "+nerr.Error()))
			} else if n > 0 {
				out.Reasons = append(out.Reasons, label(d, fmt.Sprintf("%d evidence rows of live facts are stale (their files changed since they were read)", n)))
			}
		}

		out.Reasons = append(out.Reasons, scanStateReasons(st, d, label)...)

		// Edits not committed: a tracked file that backs the domain and differs from HEAD
		// is a reason unless the graph read exactly this content.
		backing, berr := st.BackingFilePaths(d)
		if berr != nil {
			out.Reasons = append(out.Reasons, label(d, "files backing the graph could not be listed: "+berr.Error()))
			continue
		}
		out.Reasons = append(out.Reasons, e.workingTreeReasons(d, backing, nil, label)...)
	}

	if out.Counts.StaleNodes > 0 {
		out.Reasons = append(out.Reasons, fmt.Sprintf("%d nodes are stale and not yet retired", out.Counts.StaleNodes))
	}
	if requireCertified && out.Counts.Certified == 0 {
		out.Reasons = append(out.Reasons, "domain has no human-certified facts (certified required)")
		out.requireFailed = true
	}

	if !coverageKnown {
		out.EvidenceCoverage = nil
	}
	out.setCompleteness()
	return nil
}

func (out *AnswerabilityResult) setCompleteness() {
	if out.EvidenceCoverage == nil || out.Counts.TotalNodes == 0 {
		return
	}
	total := out.Counts.TotalNodes
	bad := min(total, out.Counts.StaleNodes+out.EvidenceCoverage.NodesWithoutEvidence)
	score := float64(total-bad) / float64(total)
	out.CompletenessScore = &score
}

// workingTreeReasons names the files of scope that differ from HEAD in the
// working tree or index and were not read in their current content. A git
// failure is itself a reason.
func (e *answerEval) workingTreeReasons(domain string, scope map[string]bool, extra map[string]map[string]bool, label func(d, msg string) string) []string {
	dirty, err := e.dirtyFiles()
	if err != nil {
		return []string{label(domain, "the working tree could not be compared with git: "+err.Error())}
	}
	var changed []string
	for f := range dirty {
		if scope[f] && !e.readAsItStands(domain, f, extra[f]) {
			changed = append(changed, f)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return []string{label(domain, fmt.Sprintf("%d tracked files that back the graph are modified in the working tree since they were read: %s", len(changed), nameFiles(changed)))}
}

// finish settles Status and Answerable from the reasons.
func (e *answerEval) finish(unanswerable bool) {
	out := e.out
	switch {
	case out.Status == "unanswerable":
	case unanswerable || out.requireFailed:
		out.Status = "unanswerable"
	case len(out.Reasons) == 0:
		out.Status = "answerable"
	default:
		out.Status = "partial"
	}
	out.Answerable = out.Status == "answerable"
}

// evaluateTarget answers for one resolved target node.
func (e *answerEval) evaluateTarget(tn *store.NodeRow, domainArg string, requireCertified bool) (*AnswerabilityResult, error) {
	out, st := e.out, e.st
	out.Scope = "target " + tn.NodeKey
	out.TargetFound = true
	out.TargetKey = tn.NodeKey
	d := tn.DomainKey
	label := func(_, msg string) string { return msg }
	unanswerable := false

	// The domain's counts and score stay what they are for the domain (a
	// federation sums them); they decide no reason of a targeted question.
	_, domains, err := e.scopeNodes(d)
	if err != nil {
		return nil, err
	}
	e.countActiveEdges(append(domains, d))
	if domainArg != "" && domainArg != d {
		out.Reasons = append(out.Reasons, fmt.Sprintf("target belongs to domain %s, not %s", d, domainArg))
	}

	// 1. The target itself.
	tevs, _ := st.ListEvidenceByNode(tn.NodeID)
	out.TargetCertification = graph.ComputeCertificationStatus(tevs)
	switch tn.Status {
	case "active", "external":
	case "stale":
		if retired, rerr := st.RetiredNodeIDs(d); rerr == nil && retired[tn.NodeID] {
			out.Reasons = append(out.Reasons, "target is retired: it is no longer in the code")
			unanswerable = true
		} else {
			out.Reasons = append(out.Reasons, "target is stale: its evidence awaits re-verification")
		}
	default:
		out.Reasons = append(out.Reasons, "target is "+tn.Status+" (not active)")
		unanswerable = true
	}
	if !graph.HasLiveObservation(tevs) && !graph.IsManifestInfraNode(tn) && tn.Status != "external" {
		out.Reasons = append(out.Reasons, "target has no live observation evidence")
	}
	if out.TargetCertification == "rejected" {
		out.Reasons = append(out.Reasons, "target is rejected")
		unanswerable = true
	}
	if requireCertified && out.TargetCertification != "certified" {
		out.Reasons = append(out.Reasons, "target certification is "+out.TargetCertification+" (certified required)")
		unanswerable = true
	}

	// 2. The files that back the target and its direct edges.
	type fileInfo struct {
		stale  bool
		blobs  map[string]bool
		owners []string
	}
	files := map[string]*fileInfo{}
	touch := func(path, owner string) *fileInfo {
		if path == "" {
			return nil
		}
		fi := files[path]
		if fi == nil {
			fi = &fileInfo{blobs: map[string]bool{}}
			files[path] = fi
		}
		fi.owners = append(fi.owners, owner)
		return fi
	}
	addRows := func(evs []store.EvidenceRow, owner string) {
		for _, ev := range evs {
			if !store.IsObservationRow(ev) || ev.EvidencePolarity == "negative" {
				continue
			}
			if ev.EvidenceStatus == "superseded" || ev.EvidenceStatus == "invalidated" {
				continue
			}
			fi := touch(ev.FilePath, owner)
			if fi == nil {
				continue
			}
			if ev.EvidenceStatus == "stale" {
				fi.stale = true
			}
			if ev.BlobSHA != "" && ev.EvidenceStatus != "stale" {
				fi.blobs[ev.BlobSHA] = true
			}
		}
	}
	touch(tn.FilePath, tn.NodeKey)
	addRows(tevs, tn.NodeKey)
	active := true
	var edges []store.EdgeRow
	for _, f := range []store.EdgeFilter{{FromNodeID: tn.NodeID, Active: &active}, {ToNodeID: tn.NodeID, Active: &active}} {
		es, eerr := st.ListEdges(f)
		if eerr != nil {
			out.Reasons = append(out.Reasons, "edges of the target could not be read: "+eerr.Error())
			continue
		}
		edges = append(edges, es...)
	}
	seenEdge := map[int64]bool{}
	for _, ed := range edges {
		if seenEdge[ed.EdgeID] {
			continue
		}
		seenEdge[ed.EdgeID] = true
		evs, _ := st.ListEvidenceByEdge(ed.EdgeID)
		addRows(evs, ed.EdgeKey)
	}

	// Structural failures and the rules backlog of the target's domain, per file.
	failed, unread, serr := st.StructuralFailures(d)
	if serr != nil {
		out.Reasons = append(out.Reasons, "structural extraction state could not be read: "+serr.Error())
	}
	oldRules, oerr := st.FilesWithStructuralHashNotOnPack(d, rules.PackVersion, 0)
	if oerr != nil {
		out.Reasons = append(out.Reasons, "rules backlog could not be read: "+oerr.Error())
	}
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, f := range list {
			m[f] = true
		}
		return m
	}
	failedSet, unreadSet, oldSet := in(failed), in(unread), in(oldRules)

	rep, ferr := FreshnessReportForDomain(e.g, e.repoDir, d)
	var sinceScan map[string]bool
	scannedSHA := ""
	switch {
	case ferr != nil:
		out.Reasons = append(out.Reasons, "freshness could not be determined: "+ferr.Error())
	case rep == nil:
		out.Reasons = append(out.Reasons, "freshness could not be determined")
	default:
		out.Freshness = rep
		v, known := freshnessVerdicts[rep.Status]
		switch {
		case !known:
			out.Reasons = append(out.Reasons, "freshness status "+rep.Status+" is not one this check knows")
		case rep.Status == freshness.StatusEmpty:
			out.Reasons = append(out.Reasons, v.Why)
		}
		// A scan behind HEAD (stale, diverged, structured, verified): only the
		// files of this target that moved since it matter.
		if rep.Status != freshness.StatusFresh && rep.Status != freshness.StatusEmpty && rep.Scanned != nil && rep.Scanned.SHA != "" {
			scannedSHA = rep.Scanned.SHA
			var cerr error
			sinceScan, cerr = e.changedSince(scannedSHA)
			if cerr != nil {
				out.Reasons = append(out.Reasons, "files changed since the scan could not be listed with git: "+cerr.Error())
			}
		}
	}

	var stale, failedF, unreadF, oldF, since []string
	scope := map[string]bool{}
	extra := map[string]map[string]bool{}
	for path, fi := range files {
		scope[path] = true
		extra[path] = fi.blobs
		switch {
		case failedSet[path]:
			failedF = append(failedF, path)
		case unreadSet[path]:
			unreadF = append(unreadF, path)
		}
		if oldSet[path] {
			oldF = append(oldF, path)
		}
		if fi.stale {
			stale = append(stale, path)
		}
		if sinceScan[path] && !e.readAsItStands(d, path, fi.blobs) {
			since = append(since, path)
		}
	}
	report := func(n []string, format string) {
		if len(n) > 0 {
			out.Reasons = append(out.Reasons, fmt.Sprintf(format, len(n), nameFiles(n)))
		}
	}
	report(stale, "%d files behind the target's evidence changed since they were read (stale evidence): %s")
	report(failedF, "%d files behind the target failed structural extraction: %s")
	report(unreadF, "%d files behind the target were never read: %s")
	report(oldF, "%d files behind the target await re-extraction under current rules: %s")
	report(since, "%d files behind the target changed since the scan (@"+short7(scannedSHA)+") and were not read again: %s")
	out.Reasons = append(out.Reasons, e.workingTreeReasons(d, scope, extra, label)...)

	// 3. The scan state of the target's domain.
	out.Reasons = append(out.Reasons, scanStateReasons(st, d, label)...)

	if cov, cerr := st.EvidenceCoverageReport(d); cerr != nil {
		out.Reasons = append(out.Reasons, "evidence coverage could not be read: "+cerr.Error())
	} else {
		out.EvidenceCoverage = cov
	}
	out.setCompleteness()
	e.finish(unanswerable)
	return out, nil
}

func short7(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// scanStateReasons reads what freshness does not: the domain's latest scan run
// (a run that is not finalized, paused, blocked or failed is a scan that did
// not finish), files that errored in it, and extractions it stored but never
// resolved into the graph.
func scanStateReasons(st *store.Store, domain string, label func(d, msg string) string) []string {
	var reasons []string
	run, err := st.GetLatestScanRun(domain)
	if err != nil {
		return []string{label(domain, "scan run state could not be read: "+err.Error())}
	}
	if run == nil {
		return nil
	}
	if run.Status == "failed" {
		reasons = append(reasons, label(domain, fmt.Sprintf("the latest scan run (%d) failed in phase %s", run.RunID, run.Phase)))
	} else if run.Phase != "finalized" || run.Status != "completed" {
		reasons = append(reasons, label(domain, fmt.Sprintf("the latest scan run (%d) is not finished (phase %s, status %s); its revision is still open", run.RunID, run.Phase, run.Status)))
	}
	if _, _, _, _, errored, cerr := st.GetScanCoverage(run.RevisionID, domain); cerr != nil {
		reasons = append(reasons, label(domain, "scan coverage could not be read: "+cerr.Error()))
	} else if errored > 0 {
		reasons = append(reasons, label(domain, fmt.Sprintf("%d files failed extraction in the latest scan", errored)))
	}
	if un, uerr := st.ListUnresolvedExtractions(run.RevisionID, domain); uerr != nil {
		reasons = append(reasons, label(domain, "unresolved extractions could not be read: "+uerr.Error()))
	} else if len(un) > 0 {
		reasons = append(reasons, label(domain, fmt.Sprintf("%d extractions of the latest scan are not yet resolved into the graph", len(un))))
	}
	return reasons
}
