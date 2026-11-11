package admin

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/registry"
	"github.com/alexdx2/chronicle-core/store"
)

func setupTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	reg, _ := registry.LoadDefaults()
	g := graph.New(s, reg)
	manifestPath := filepath.Join(dir, "chronicle.domain.yaml")
	os.WriteFile(manifestPath, []byte("domain: test\nrepositories:\n  - name: test\n    path: .\n"), 0644)
	return NewServer(g, s, 0, manifestPath, false, dir)
}

func TestHandleStats(t *testing.T) {
	srv := setupTestServer(t)
	req := httptest.NewRequest("GET", "/api/stats?domain=orders", nil)
	w := httptest.NewRecorder()
	srv.handleStats(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

func TestHandleRequests(t *testing.T) {
	srv := setupTestServer(t)
	srv.store.LogRequest(store.RequestLogEntry{ToolName: "test", ParamsJSON: "{}", DurationMs: 5})
	req := httptest.NewRequest("GET", "/api/requests", nil)
	w := httptest.NewRecorder()
	srv.handleRequests(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var entries []store.RequestLogEntry
	json.NewDecoder(w.Body).Decode(&entries)
	if len(entries) != 1 {
		t.Errorf("count = %d, want 1", len(entries))
	}
}

func TestHandleValidate(t *testing.T) {
	srv := setupTestServer(t)
	req := httptest.NewRequest("POST", "/api/validate", nil)
	w := httptest.NewRecorder()
	srv.handleValidate(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var result map[string]any
	json.NewDecoder(w.Body).Decode(&result)
	if result["valid"] != true {
		t.Error("expected valid=true for empty graph")
	}
}

func TestHandleGraph(t *testing.T) {
	srv := setupTestServer(t)
	req := httptest.NewRequest("GET", "/api/graph?domain=orders", nil)
	w := httptest.NewRecorder()
	srv.handleGraph(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

func TestHandleGraphEmitsTrustScore(t *testing.T) {
	srv := setupTestServer(t)
	rev, _ := srv.store.CreateRevision("orders", "", "sha1", "manual", "full", "{}")
	idA, _ := srv.store.UpsertNode(store.NodeRow{
		NodeKey: "code:provider:orders:a", Layer: "code", NodeType: "provider",
		DomainKey: "orders", Name: "AService", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.75,
	})
	idB, _ := srv.store.UpsertNode(store.NodeRow{
		NodeKey: "code:provider:orders:b", Layer: "code", NodeType: "provider",
		DomainKey: "orders", Name: "BService", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.75,
	})
	srv.store.UpsertEdge(store.EdgeRow{
		EdgeKey:    "code:provider:orders:a->code:provider:orders:b:INJECTS",
		FromNodeID: idA, ToNodeID: idB, EdgeType: "INJECTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.65,
	})

	req := httptest.NewRequest("GET", "/api/graph?domain=orders", nil)
	w := httptest.NewRecorder()
	srv.handleGraph(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	var resp struct {
		Nodes []map[string]any `json:"nodes"`
		Edges []map[string]any `json:"edges"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Nodes) == 0 || len(resp.Edges) == 0 {
		t.Fatalf("expected nodes and edges, got %d nodes %d edges", len(resp.Nodes), len(resp.Edges))
	}
	for _, n := range resp.Nodes {
		ts, ok := n["trust_score"]
		if !ok {
			t.Fatalf("node %v missing trust_score", n["node_key"])
		}
		if n["node_key"] == "code:provider:orders:a" && ts != 0.75 {
			t.Errorf("node trust_score = %v, want 0.75", ts)
		}
	}
	for _, e := range resp.Edges {
		ts, ok := e["trust_score"]
		if !ok {
			t.Fatalf("edge %v missing trust_score", e["edge_key"])
		}
		if e["edge_type"] == "INJECTS" && ts != 0.65 {
			t.Errorf("edge trust_score = %v, want 0.65", ts)
		}
	}
}

// 2026-08-07 scoped re-review finding: handleGraph looked up manifest infra
// nodes via the RAW manifest.InfraEntry.InfraNodeKey() against stored
// NodeKeys, which the writers (discover.go, mcpserver/server.go) canonicalize
// via graph.CanonicalNodeKey. A manifest address that isn't already
// lowercase-kebab (e.g. "MyRedis.Internal:6379") stored as
// "infra:cache:test:myredis.internal-6379" but was looked up as
// "infra:cache:test:MyRedis.Internal-6379" — the lookup missed and the
// USES_INFRA edge silently vanished from the dashboard. (Task 6 later moved
// InfraNodeKey to a 4-segment layer:type:domain:name shape — the domain
// segment here is "test", matching the manifest domain / infra node's
// DomainKey below.)
func TestHandleGraph_UsesInfraEdgeSurvivesNonCanonicalManifestAddress(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	reg, _ := registry.LoadDefaults()
	g := graph.New(s, reg)

	manifestPath := filepath.Join(dir, "chronicle.domain.yaml")
	manifestYAML := `domains:
  - name: test
    scan:
      include:
        - "src/**"
infrastructure:
  - name: MyRedis
    type: cache
    address: "MyRedis.Internal:6379"
`
	if err := os.WriteFile(manifestPath, []byte(manifestYAML), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Controller node so "test" is recognized as a backend domain.
	if _, err := s.UpsertNode(store.NodeRow{
		NodeKey: "code:controller:test:tom-controller", Layer: "code", NodeType: "controller",
		DomainKey: "test", Name: "TomController", Status: "active",
	}); err != nil {
		t.Fatalf("UpsertNode controller: %v", err)
	}

	// Infra node stored the way discover.go now writes it: canonicalized.
	rawKey := manifest.InfraEntry{Name: "MyRedis", Type: "cache", Address: "MyRedis.Internal:6379"}.InfraNodeKey("test")
	canonicalKey := graph.CanonicalNodeKey(rawKey)
	if canonicalKey == rawKey {
		t.Fatalf("fixture invalid: raw key %q is already canonical, test would not catch a raw lookup", rawKey)
	}
	infraID, err := s.UpsertNode(store.NodeRow{
		NodeKey: canonicalKey, Layer: "infra", NodeType: "cache",
		DomainKey: "test", Name: "MyRedis", Status: "active",
	})
	if err != nil {
		t.Fatalf("UpsertNode infra: %v", err)
	}

	srv := NewServer(g, s, 0, manifestPath, false, dir)
	req := httptest.NewRequest("GET", "/api/graph?domain=test", nil)
	w := httptest.NewRecorder()
	srv.handleGraph(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	var resp struct {
		Edges []map[string]any `json:"edges"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Edges) == 0 {
		t.Fatal("no edges — assertion would pass vacuously")
	}
	var found bool
	for _, e := range resp.Edges {
		if e["edge_type"] != "USES_INFRA" {
			continue
		}
		toID, ok := e["to_node_id"].(float64)
		if ok && int64(toID) == infraID {
			found = true
		}
	}
	if !found {
		t.Errorf("no USES_INFRA edge to infra node %d (key %q); edges = %v", infraID, canonicalKey, resp.Edges)
	}
}

func TestHandleLowConfidence(t *testing.T) {
	srv := setupTestServer(t)
	req := httptest.NewRequest("GET", "/api/low-confidence", nil)
	w := httptest.NewRecorder()
	srv.handleLowConfidence(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

func TestHandleLowConfidenceFiltersByTrustScore(t *testing.T) {
	srv := setupTestServer(t)
	rev, _ := srv.store.CreateRevision("orders", "", "sha1", "manual", "full", "{}")
	idA, _ := srv.store.UpsertNode(store.NodeRow{
		NodeKey: "code:provider:orders:a", Layer: "code", NodeType: "provider",
		DomainKey: "orders", Name: "AService", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
	})
	idB, _ := srv.store.UpsertNode(store.NodeRow{
		NodeKey: "code:provider:orders:b", Layer: "code", NodeType: "provider",
		DomainKey: "orders", Name: "BService", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0, TrustScore: 0.9,
	})
	// Low trust, high confidence — must be reported.
	srv.store.UpsertEdge(store.EdgeRow{
		EdgeKey:    "code:provider:orders:a->code:provider:orders:b:INJECTS",
		FromNodeID: idA, ToNodeID: idB, EdgeType: "INJECTS", DerivationKind: "hard",
		Active: true, LastSeenRevisionID: rev, Confidence: 0.95, Freshness: 1.0, TrustScore: 0.5,
	})
	// High trust, low confidence — must NOT be reported (filter is on trust score).
	srv.store.UpsertEdge(store.EdgeRow{
		EdgeKey:    "code:provider:orders:b->code:provider:orders:a:CALLS_SERVICE",
		FromNodeID: idB, ToNodeID: idA, EdgeType: "CALLS_SERVICE", DerivationKind: "soft",
		Active: true, LastSeenRevisionID: rev, Confidence: 0.5, Freshness: 1.0, TrustScore: 0.95,
	})

	req := httptest.NewRequest("GET", "/api/low-confidence", nil)
	w := httptest.NewRecorder()
	srv.handleLowConfidence(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var result []map[string]any
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("count = %d, want 1 (only the low-trust edge): %v", len(result), result)
	}
	if result[0]["edge_type"] != "INJECTS" {
		t.Errorf("edge_type = %v, want INJECTS", result[0]["edge_type"])
	}
	if result[0]["trust_score"] != 0.5 {
		t.Errorf("trust_score = %v, want 0.5", result[0]["trust_score"])
	}
	if result[0]["confidence"] != 0.95 {
		t.Errorf("confidence = %v, want 0.95", result[0]["confidence"])
	}
}

func TestHandleScans(t *testing.T) {
	srv := setupTestServer(t)
	req := httptest.NewRequest("GET", "/api/scans?domain=orders", nil)
	w := httptest.NewRecorder()
	srv.handleScans(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

func TestHandleRequestsSince(t *testing.T) {
	srv := setupTestServer(t)
	srv.store.LogRequest(store.RequestLogEntry{ToolName: "a", ParamsJSON: "{}", DurationMs: 1})
	srv.store.LogRequest(store.RequestLogEntry{ToolName: "b", ParamsJSON: "{}", DurationMs: 2})
	req := httptest.NewRequest("GET", "/api/requests?since=1", nil)
	w := httptest.NewRecorder()
	srv.handleRequests(w, req)
	if w.Code != 200 {
		t.Errorf("status = %d, want 200", w.Code)
	}
	var entries []store.RequestLogEntry
	json.NewDecoder(w.Body).Decode(&entries)
	if len(entries) != 1 {
		t.Errorf("count = %d, want 1", len(entries))
	}
}

func TestHandleGraphDomains(t *testing.T) {
	s := setupTestServer(t)
	rev, _ := s.getStore().CreateRevision("orders", "", "sha1", "manual", "full", "{}")
	s.getStore().UpsertNode(store.NodeRow{
		NodeKey: "code:controller:orders:oc", Layer: "code", NodeType: "controller",
		DomainKey: "orders", Name: "OrderController", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0,
	})
	s.getStore().UpsertNode(store.NodeRow{
		NodeKey: "code:provider:orders:os", Layer: "code", NodeType: "provider",
		DomainKey: "orders", Name: "OrderService", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0,
	})
	s.getStore().UpsertNode(store.NodeRow{
		NodeKey: "contract:endpoint:orders:post_orders", Layer: "contract", NodeType: "endpoint",
		DomainKey: "orders", Name: "POST /orders", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0,
	})
	s.getStore().UpsertNode(store.NodeRow{
		NodeKey: "code:controller:vouchers:vc", Layer: "code", NodeType: "controller",
		DomainKey: "vouchers", Name: "VoucherController", Status: "active",
		LastSeenRevisionID: rev, Confidence: 0.9, Freshness: 1.0,
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/graph/domains", nil)
	s.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp struct {
		Domains []struct {
			DomainKey string         `json:"domain_key"`
			NodeCount int            `json:"node_count"`
			ByLayer   map[string]int `json:"by_layer"`
			ByType    map[string]int `json:"by_type"`
		} `json:"domains"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(resp.Domains) < 2 {
		t.Fatalf("expected at least 2 domains, got %d", len(resp.Domains))
	}

	var orders *struct {
		DomainKey string         `json:"domain_key"`
		NodeCount int            `json:"node_count"`
		ByLayer   map[string]int `json:"by_layer"`
		ByType    map[string]int `json:"by_type"`
	}
	for i := range resp.Domains {
		if resp.Domains[i].DomainKey == "orders" {
			orders = &resp.Domains[i]
		}
	}
	if orders == nil {
		t.Fatal("orders domain not found")
	}
	if orders.NodeCount != 3 {
		t.Errorf("orders node_count = %d, want 3", orders.NodeCount)
	}
	if orders.ByLayer["code"] != 2 {
		t.Errorf("orders code layer = %d, want 2", orders.ByLayer["code"])
	}
}

// TestHandleInsights proves the dashboard can read the deterministic insights
// report (hot paths, verification targets) over HTTP.
func TestHandleInsights(t *testing.T) {
	srv := setupTestServer(t)

	req := httptest.NewRequest("GET", "/api/insights?domain=", nil)
	rec := httptest.NewRecorder()
	srv.handleInsights(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		HotPathTargets      []any `json:"hot_path_targets"`
		VerificationTargets []any `json:"verification_targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	// Empty graph: sections exist (never null-panic in the UI), just empty.
	if out.HotPathTargets == nil {
		t.Fatalf("hot_path_targets must be present (empty array), body: %s", rec.Body.String())
	}
}

// TestAnalyticsEdgeCategory proves the new analytical edge types carry a visual
// category so CHANGES_WITH/SIMILAR_TO edges are distinguishable in the graph.
func TestAnalyticsEdgeCategory(t *testing.T) {
	cats := DefaultEdgeCategories
	a, ok := cats["analytics"]
	if !ok {
		t.Fatal("analytics edge category missing")
	}
	if a.Types["CHANGES_WITH"] == "" || a.Types["SIMILAR_TO"] == "" {
		t.Fatalf("analytics category must map CHANGES_WITH and SIMILAR_TO, got %+v", a.Types)
	}
}

// setupTestServerInGitRepo builds a server whose project dir is a real git
// repo with one commit — freshness has nothing to compare against otherwise.
func setupTestServerInGitRepo(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir,
			"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a.ts"), []byte("export const a = 1\n"), 0644)
	run("add", "a.ts")
	run("commit", "-q", "-m", "a")

	s, err := store.Open(filepath.Join(dir, ".depbot", "chronicle.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	reg, _ := registry.LoadDefaults()
	g := graph.New(s, reg)
	manifestPath := filepath.Join(dir, "chronicle.domain.yaml")
	os.WriteFile(manifestPath, []byte("domain: test\nrepositories:\n  - name: test\n    path: .\n"), 0644)
	return NewServer(g, s, 0, manifestPath, false, dir), dir
}

func TestHandleFreshness(t *testing.T) {
	srv, dir := setupTestServerInGitRepo(t)
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(head))
	if _, err := srv.store.CreateRevision("test", "", sha, "manual", "full", "{}"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("GET", "/api/freshness", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var rep map[string]any
	if err := json.NewDecoder(w.Body).Decode(&rep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rep["status"] != "fresh" {
		t.Fatalf("status = %v, want fresh\n%+v", rep["status"], rep)
	}
	if msg, _ := rep["message"].(string); msg == "" {
		t.Fatal("message must carry the human line the header renders")
	}
}

func TestHandleFreshnessEmptyStore(t *testing.T) {
	srv, _ := setupTestServerInGitRepo(t)
	req := httptest.NewRequest("GET", "/api/freshness", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var rep map[string]any
	json.NewDecoder(w.Body).Decode(&rep)
	if rep["status"] != "empty" {
		t.Fatalf("status = %v, want empty", rep["status"])
	}
}

// The header line must describe the domain the page is showing. With two
// domains scanned at different commits, ?domain= decides which one is reported.
func TestHandleFreshnessFollowsSelectedDomain(t *testing.T) {
	srv, dir := setupTestServerInGitRepo(t)
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	headSHA := strings.TrimSpace(string(head))

	// "old" was scanned at a commit that no longer is HEAD; "current" is at HEAD.
	// "current" is the newest revision, so a domain-blind report would pick it.
	if _, err := srv.store.CreateRevision("old", "", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "manual", "full", "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.CreateRevision("current", "", headSHA, "manual", "full", "{}"); err != nil {
		t.Fatal(err)
	}

	get := func(domain string) map[string]any {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/freshness?domain="+domain, nil)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var rep map[string]any
		if err := json.NewDecoder(w.Body).Decode(&rep); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return rep
	}

	cur := get("current")
	if cur["domain"] != "current" || cur["status"] != "fresh" {
		t.Fatalf("domain=current: got %v / %v", cur["domain"], cur["status"])
	}
	old := get("old")
	if old["domain"] != "old" || old["status"] != "diverged" {
		t.Fatalf("domain=old: got %v / %v", old["domain"], old["status"])
	}
}

// C6: /api/info lists the domain keys the database has, even when the
// manifest names the domain differently. (Handler tests live in this package;
// there is no top-level admin/ handler.)
func TestInfo_ListsDomainKeys(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	reg, _ := registry.LoadDefaults()
	g := graph.New(s, reg)
	manifestPath := filepath.Join(dir, "chronicle.domain.yaml")
	os.WriteFile(manifestPath, []byte("domains:\n  - name: okeep.auto (autocar)\n"), 0644)
	if _, err := s.UpsertNode(store.NodeRow{
		NodeKey: "code:service:auto:web", Layer: "code", NodeType: "service",
		DomainKey: "auto", Name: "web", Status: "active",
	}); err != nil {
		t.Fatalf("UpsertNode: %v", err)
	}
	srv := NewServer(g, s, 0, manifestPath, false, dir)
	w := httptest.NewRecorder()
	srv.handleInfo(w, httptest.NewRequest("GET", "/api/info", nil))
	var resp struct {
		DomainKeys []string `json:"domain_keys"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.DomainKeys) != 1 || resp.DomainKeys[0] != "auto" {
		t.Fatalf("domain_keys = %v, want [auto]", resp.DomainKeys)
	}
}
