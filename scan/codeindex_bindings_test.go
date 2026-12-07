package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// bindingsOf reads the deploy bindings of a tree of files the way the config pass does.
func bindingsOf(t *testing.T, files map[string]string) []string {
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
	sort.Strings(names)
	tab, _ := ReadConfigHosts(dir, names)
	var out []string
	for _, b := range tab.Bindings {
		out = append(out, fmt.Sprintf("%s %s [%s] -> %s @%s:%d", b.Unit, b.Var, b.Env, b.Target, b.Site.File, b.Site.Line))
	}
	sort.Strings(out)
	return out
}

func wantBindings(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("bindings:\n got %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

func TestBindings_Helm(t *testing.T) {
	got := bindingsOf(t, map[string]string{
		"charts/pricer/values.yaml": "app:\n  name: acme-pricer\nenv:\n  - name: LOG_LEVEL\n    value: info\n  - name: RATES_URL\n    value: http://acme-rates.{{ .Release.Namespace }}.svc.cluster.local:8080\n  # - name: RATES_URL\n  #   value: http://old-rates:80\n",
		"values-prod.yaml":          "pricer:\n  env:\n    - name: RATES_URL\n      value: http://acme-rates.billing.svc.cluster.local:8080\n",
	})
	wantBindings(t, got,
		"acme-pricer RATES_URL [base] -> acme-rates @charts/pricer/values.yaml:7",
		"acme-pricer RATES_URL [prod] -> acme-rates @values-prod.yaml:4")
}

func TestBindings_Compose(t *testing.T) {
	got := bindingsOf(t, map[string]string{
		"docker-compose.yml":          "services:\n  rates:\n    image: ghcr.io/acme/acme-rates:${TAG:-latest}\n  sync:\n    image: ghcr.io/acme/acme-sync:1\n    environment:\n      RATES_URL: http://rates:${RATES_PORT:-80}\n      DATABASE_URL: sqlite:////data/x.db\n      MODE: fast\n    env_file: [env/sync.env]\n",
		"docker-compose.override.yml": "services:\n  sync:\n    build: ../sync\n    environment:\n      RATES_URL: http://rates:8081\n",
		"env/sync.env":                "# comment\nBILLING_URL=http://billing:9000\n# OLD_URL=http://old:1\nTIMEOUT=5\n",
		".env":                        "RATES_PORT=8000\n",
	})
	wantBindings(t, got,
		"acme-sync BILLING_URL [base] -> billing @env/sync.env:2",
		"acme-sync RATES_URL [base] -> acme-rates @docker-compose.yml:7",
		"acme-sync RATES_URL [local] -> acme-rates @docker-compose.override.yml:5")
}

func TestBindings_Kustomize(t *testing.T) {
	got := bindingsOf(t, map[string]string{
		"base/kustomization.yaml":          "resources: [app.yaml]\nconfigMapGenerator:\n  - name: app-env\n    literals:\n      - MODE=prod\n      - GEO_URL=http://acme-geo:3000\n",
		"base/app.yaml":                    "kind: Deployment\nmetadata:\n  name: app\nspec:\n  template:\n    spec:\n      containers:\n        - name: c\n          image: acme-app\n          envFrom:\n            - configMapRef:\n                name: app-env\n",
		"overlays/prod/kustomization.yaml": "resources: [../../base]\nconfigMapGenerator:\n  - name: app-env\n    behavior: merge\n    literals:\n      - GEO_URL=http://acme-geo.geo.svc.cluster.local:3000\npatches:\n  - path: p.yaml\n",
		"overlays/prod/p.yaml":             "kind: Deployment\nmetadata:\n  name: app\nspec:\n  template:\n    spec:\n      containers:\n        - name: c\n          env:\n            - name: AUTH_URL\n              value: http://acme-auth:80\n",
	})
	wantBindings(t, got,
		"acme-app AUTH_URL [prod] -> acme-auth @overlays/prod/p.yaml:11",
		"acme-app GEO_URL [base] -> acme-geo @base/kustomization.yaml:6",
		"acme-app GEO_URL [prod] -> acme-geo @overlays/prod/kustomization.yaml:6")
}

func TestBindings_Terraform(t *testing.T) {
	got := bindingsOf(t, map[string]string{
		"task.tf":          "locals {\n  registry = \"r.example/acme\"\n}\nresource \"aws_service_discovery_service\" \"geo\" {\n  name = \"acme-geo\"\n}\nresource \"aws_ecs_task_definition\" \"t\" {\n  container_definitions = jsonencode([\n    {\n      image = \"${local.registry}/acme-tracker:${var.tag}\"\n      environment = [\n        { name = \"GEO_URL\", value = \"http://${aws_service_discovery_service.geo.name}.corp.internal:80\" },\n        { name = \"RATES_URL\", value = var.rates_url },\n        { name = \"MODE\", value = \"fast\" },\n        # { name = \"OLD_URL\", value = \"http://old:1\" },\n      ]\n    }\n  ])\n}\n",
		"variables.tf":     "variable \"rates_url\" {\n  default = \"http://acme-rates.corp.internal:80\"\n}\n",
		"envs/prod.tfvars": "rates_url = \"http://acme-rates-prod.corp.internal\"\n",
	})
	wantBindings(t, got,
		"acme-tracker GEO_URL [base] -> acme-geo @task.tf:12",
		"acme-tracker RATES_URL [base] -> acme-rates @task.tf:13",
		"acme-tracker RATES_URL [prod] -> acme-rates-prod @envs/prod.tfvars:1")
}

func TestBindingTarget(t *testing.T) {
	cases := []struct {
		v, name string
		ok      bool
	}{
		{"http://localhost:8080", "X_URL", false},
		{"postgres://db:5432/x", "DATABASE_URL", false},
		{"info", "LOG_LEVEL", false},
		{"grpc-svc.ns.svc.cluster.local:9090", "SVC_ADDR", true},
		{"15s", "POLL_INTERVAL", false},
		{"https://api.stripe.com/v1", "STRIPE_URL", true},
	}
	for _, c := range cases {
		if _, ok := bindingTarget(c.name, c.v); ok != c.ok {
			t.Errorf("bindingTarget(%s, %q) = %v", c.name, c.v, ok)
		}
	}
	if n, _ := bindingTarget("U_URL", "https://api.stripe.com/v1"); n != "api.stripe.com" {
		t.Errorf("a public host names itself, got %q", n)
	}
}

// A per-machine .env that is not in scope (untracked, ignored) never fills a ${VAR}: the same
// repository must give the same bindings on a developer machine and in CI. A tracked defaults file
// stands in, and the ignored .env is a ledger row.
func TestBindings_UntrackedDotenvIsNotRead(t *testing.T) {
	dir := t.TempDir()
	compose := "services:\n  rates:\n    image: ghcr.io/acme/acme-rates:1\n  sync:\n    image: ghcr.io/acme/acme-sync:1\n    environment:\n      RATES_URL: http://rates:${RATES_PORT:-80}\n"
	for p, body := range map[string]string{
		"docker-compose.yml": compose,
		".env":               "RATES_PORT=9999\n", // on disk, not in the file list
		".env.example":       "RATES_PORT=8000\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tab, _ := ReadConfigHosts(dir, []string{".env.example", "docker-compose.yml"})
	var got []string
	for _, b := range tab.Bindings {
		got = append(got, b.Unit+" "+b.Var+" -> "+b.Target)
	}
	wantBindings(t, got, "acme-sync RATES_URL -> acme-rates")
	for _, b := range tab.Bindings {
		if strings.Contains(b.Value, "9999") {
			t.Errorf("a value of the untracked .env reached a binding: %+v", b)
		}
	}
	seen := false
	for _, s := range tab.Skipped {
		seen = seen || s.File == ".env" && s.Code == "W7-BIND-UNTRACKED-ENV"
	}
	if !seen {
		t.Errorf("no ledger row for the ignored .env: %+v", tab.Skipped)
	}
}
