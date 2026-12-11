package scan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W13b part 2: units and address tables, read from deployment documents.

func w13uTab(t *testing.T, files map[string]string, tracked ...string) *graph.ConfigHosts {
	t.Helper()
	dir := t.TempDir()
	var names []string
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, p)
	}
	if len(tracked) > 0 {
		names = tracked
	}
	sort.Strings(names)
	tab, _ := ReadConfigHosts(dir, names)
	return tab
}

func w13uUnit(tab *graph.ConfigHosts, name string) (graph.DeployUnit, bool) {
	for _, u := range tab.Units {
		if u.Name == name {
			return u, true
		}
	}
	return graph.DeployUnit{}, false
}

func w13uJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// 1: two compose units, one with every field, one bare.
func TestW13u_ComposeUnitsKeepWhatTheDocumentGives(t *testing.T) {
	tab := w13uTab(t, map[string]string{"docker-compose.yml": `services:
  sync:
    image: registry.example:5000/acme/acme-sync:1.2@sha256:abcdef
    container_name: sync-1
    hostname: sync.local
    build:
      context: ../sync
    networks:
      back:
        aliases: [syncer]
    ports:
      - "127.0.0.1:8080:80/tcp"
      - 9000
  bare:
    command: run
`})
	u, ok := w13uUnit(tab, "acme-sync")
	if !ok {
		t.Fatalf("units = %+v", tab.Units)
	}
	if got := w13uJSON(u.Names); got != `[{"name":"sync","kind":"unit"},{"name":"sync-1","kind":"container"},{"name":"sync.local","kind":"hostname"},{"name":"syncer","kind":"network_alias"}]` {
		t.Errorf("names = %s", got)
	}
	if u.Image != "registry.example:5000/acme/acme-sync" || u.Build != "../sync" || strings.Join(u.Ports, ",") != "80,9000" {
		t.Errorf("unit = %+v", u)
	}
	if u.Site.File != "docker-compose.yml" || u.Site.Line != 2 {
		t.Errorf("site = %+v", u.Site)
	}
	b, ok := w13uUnit(tab, "bare")
	if !ok {
		t.Fatalf("no bare unit: %+v", tab.Units)
	}
	if b.Image != "" || b.Build != "" || len(b.Ports) != 0 || w13uJSON(b.Names) != `[{"name":"bare","kind":"unit"}]` {
		t.Errorf("bare = %+v", b)
	}
}

// 2: a workload, a service object that selects it by labels, an ingress routed to that service.
func TestW13u_WorkloadNamesHoldServiceObjectAndIngressHost(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"k8s/orders.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: orders-deploy
spec:
  template:
    metadata:
      labels:
        app: orders
    spec:
      containers:
        - name: api
          image: ghcr.io/acme/reservations:1
          ports:
            - containerPort: 8080
`,
		"k8s/svc.yaml": `kind: Service
metadata:
  name: reservations-api
spec:
  selector:
    app: orders
`,
		"k8s/ingress.yaml": `kind: Ingress
metadata:
  name: edge
spec:
  rules:
    - host: shop.example.com
      http:
        paths:
          - path: /
            backend:
              service:
                name: reservations-api
`,
	})
	u, ok := w13uUnit(tab, "reservations")
	if !ok {
		t.Fatalf("units = %+v", tab.Units)
	}
	got := w13uJSON(u.Names)
	want := `[{"name":"api","kind":"container"},{"name":"orders-deploy","kind":"unit"},{"name":"reservations-api","kind":"service"},{"name":"shop.example.com","kind":"ingress_host"}]`
	if got != want {
		t.Errorf("names = %s\nwant    %s", got, want)
	}
	if u.Image != "ghcr.io/acme/reservations" || strings.Join(u.Ports, ",") != "8080" {
		t.Errorf("unit = %+v", u)
	}
}

func w13uRows(tab *graph.ConfigHosts) []string {
	var out []string
	for _, b := range tab.Bindings {
		out = append(out, fmt.Sprintf("unit=%q %s [%s] -> %s @%s:%d %s nounit=%v", b.Unit, b.Var, b.Env, b.Target, b.Site.File, b.Site.Line, b.Origin, b.NoUnit))
	}
	sort.Strings(out)
	return out
}

// 3: an env file referenced by nothing: its address rows are bindings with no unit, the
// environment is taken from the path, the non-address row is not a binding.
func TestW13u_EnvFileNobodyReferencesIsAnAddressTable(t *testing.T) {
	tab := w13uTab(t, map[string]string{"deploy/envs/prod.env": "ORDERS_URL=http://orders.shop.svc.cluster.local:8080\nBILLING_URL=http://billing:9000\nLOG_LEVEL=info\nSTOCK_ADDR=stock:7000\n"})
	got := w13uRows(tab)
	want := []string{
		`unit="" BILLING_URL [prod] -> billing @deploy/envs/prod.env:2 deploy nounit=true`,
		`unit="" ORDERS_URL [prod] -> orders @deploy/envs/prod.env:1 deploy nounit=true`,
		`unit="" STOCK_ADDR [prod] -> stock @deploy/envs/prod.env:4 deploy nounit=true`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// 4: the same env file referenced by a unit: the unit's bindings, nothing written twice.
func TestW13u_EnvFileAUnitReferencesIsNotAlsoATable(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"deploy/docker-compose.yml": "services:\n  sync:\n    image: acme/acme-sync:1\n    env_file: [envs/prod.env]\n",
		"deploy/envs/prod.env":      "ORDERS_URL=http://orders:8080\nLOG_LEVEL=info\n",
	})
	got := w13uRows(tab)
	if len(got) != 1 || !strings.Contains(got[0], `unit="acme-sync" ORDERS_URL`) || !strings.Contains(got[0], "nounit=false") {
		t.Errorf("rows = %v", got)
	}
}

// 5: a config-map style data block of addresses.
func TestW13u_ConfigMapDataIsAnAddressTable(t *testing.T) {
	tab := w13uTab(t, map[string]string{"k8s/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: addresses\ndata:\n  GATEWAY_URL: \"http://gw.shop.svc.cluster.local:8080\"\n  ORDERS_URL: \"http://orders:8083\"\n  MODE: fast\n"})
	got := w13uRows(tab)
	want := []string{
		`unit="" GATEWAY_URL [base] -> gw @k8s/cm.yaml:6 deploy nounit=true`,
		`unit="" ORDERS_URL [base] -> orders @k8s/cm.yaml:7 deploy nounit=true`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// a workload that takes the config map by name owns its rows
	tab = w13uTab(t, map[string]string{
		"k8s/cm.yaml":  "kind: ConfigMap\nmetadata:\n  name: addresses\ndata:\n  ORDERS_URL: \"http://orders:8083\"\n",
		"k8s/dep.yaml": "kind: Deployment\nmetadata:\n  name: web\nspec:\n  template:\n    spec:\n      containers:\n        - name: web\n          image: acme/web\n          envFrom:\n            - configMapRef:\n                name: addresses\n",
	})
	got = w13uRows(tab)
	if len(got) != 1 || !strings.Contains(got[0], `unit="web"`) || !strings.Contains(got[0], "nounit=false") {
		t.Errorf("rows = %v", got)
	}
}

// 6: a file git does not track is not read (W7-BIND-UNTRACKED-ENV).
func TestW13u_UntrackedEnvFileIsNotRead(t *testing.T) {
	tab := w13uTab(t, map[string]string{
		"deploy/docker-compose.yml": "services:\n  sync:\n    image: acme/acme-sync:1\n    env_file: [envs/local.env]\n",
		"deploy/envs/local.env":     "ORDERS_URL=http://orders:8080\n",
		"deploy/envs/other.env":     "BILLING_URL=http://billing:80\n",
	}, "deploy/docker-compose.yml")
	if got := w13uRows(tab); len(got) != 0 {
		t.Errorf("rows from untracked files: %v", got)
	}
	seen := false
	for _, s := range tab.Skipped {
		seen = seen || s.File == "deploy/envs/local.env" && s.Code == "W7-BIND-UNTRACKED-ENV"
	}
	if !seen {
		t.Errorf("no ledger row: %+v", tab.Skipped)
	}
}

// the address test of a table is the one test of the unit environments: a loopback value is no binding.
func TestW13u_LoopbackRowOfATableIsNoBinding(t *testing.T) {
	tab := w13uTab(t, map[string]string{"deploy/envs/dev.env": "ORDERS_URL=http://localhost:8083\nBILLING_URL=http://billing:9000\n"})
	if got := w13uRows(tab); len(got) != 1 || !strings.Contains(got[0], "BILLING_URL [dev]") {
		t.Errorf("rows = %v", got)
	}
}
