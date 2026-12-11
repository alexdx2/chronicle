package scan

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/graph"
)

// W13b part 5, Part D: a deployment document says whose table it is. A build context that is the directory the
// deployment documents stand in names nothing; a config map named for a unit is that unit's table; the namespace
// of an object says its environment when the path says none.

// w13dTab reads the files and returns the table and the directory they stand in.
func w13dTab(t *testing.T, files map[string]string) (*graph.ConfigHosts, string) {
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
	return tab, dir
}

func w13dUnits(tab *graph.ConfigHosts) []string {
	var out []string
	for _, u := range tab.Units {
		out = append(out, u.Name)
	}
	sort.Strings(out)
	return out
}

// w13dRowUnits lists "var=unit" (unit "" for a row of a table that names none), sorted.
func w13dRowUnits(tab *graph.ConfigHosts) []string {
	var out []string
	for _, b := range tab.Bindings {
		out = append(out, b.Var+"="+b.Unit)
	}
	sort.Strings(out)
	return out
}

const w13dEnvFile = "ORDERS_URL=http://orders:8080\nBILLING_URL=http://billing:9000\nLOG_LEVEL=info\n"

// D1: a build context that is the directory the compose file stands in, in a directory of deployment documents,
// names nothing: the unit is the key the document gives the service. A context that leads to a directory of its own
// keeps that directory's name; the context of a document at the repository root is what it gave before.
func TestW13d_BuildContextOfADeploymentDirectoryNamesNothing(t *testing.T) {
	compose := func(build string) map[string]string {
		return map[string]string{
			"deploy/docker-compose.yml": "services:\n  tw-edge:\n    " + build + "\n    env_file:\n      - ./base/services.env\n",
			"deploy/base/services.env":  w13dEnvFile,
		}
	}
	for _, build := range []string{"build: .", "build: ./", "build:\n      context: ."} {
		tab, _ := w13dTab(t, compose(build))
		if got := strings.Join(w13dRowUnits(tab), ","); got != "BILLING_URL=tw-edge,ORDERS_URL=tw-edge" {
			t.Errorf("%q: rows = %s, want both rows of the service's key", build, got)
		}
		if got := strings.Join(w13dUnits(tab), ","); got != "tw-edge" {
			t.Errorf("%q: units = %s, want tw-edge (the directory deploy is no unit)", build, got)
		}
	}
	// a context that leads to a directory with a name of its own
	for build, want := range map[string]string{"build: ../billing": "billing", "build: ./services/sync": "sync", "build: ../k8s-tools": "k8s-tools"} {
		tab, _ := w13dTab(t, compose(build))
		if got := strings.Join(w13dRowUnits(tab), ","); got != "BILLING_URL="+want+",ORDERS_URL="+want {
			t.Errorf("%q: rows = %s, want the unit %q", build, got, want)
		}
	}
	// a context that is a directory of deployment documents further down is no name either
	tab, _ := w13dTab(t, compose("build: ../deployments"))
	if got := strings.Join(w13dRowUnits(tab), ","); got != "BILLING_URL=tw-edge,ORDERS_URL=tw-edge" {
		t.Errorf("a context named deployments: rows = %s", got)
	}
}

// D1: the document at the repository root, and a context that is the repository root, keep what they give today:
// the name of the directory the repository stands in.
func TestW13d_BuildContextOfTheRepositoryRootKeepsItsName(t *testing.T) {
	tab, dir := w13dTab(t, map[string]string{
		"docker-compose.yml": "services:\n  edge:\n    build: .\n    env_file: [./base/services.env]\n",
		"base/services.env":  w13dEnvFile,
	})
	want := strings.ToLower(filepath.Base(dir))
	if got := strings.Join(w13dRowUnits(tab), ","); got != "BILLING_URL="+want+",ORDERS_URL="+want {
		t.Errorf("root compose: rows = %s, want the root's name %q", got, want)
	}
	tab, dir = w13dTab(t, map[string]string{
		"deploy/docker-compose.yml": "services:\n  edge:\n    build: ..\n    env_file: [./base/services.env]\n",
		"deploy/base/services.env":  w13dEnvFile,
	})
	want = strings.ToLower(filepath.Base(dir))
	if got := strings.Join(w13dRowUnits(tab), ","); got != "BILLING_URL="+want+",ORDERS_URL="+want {
		t.Errorf("a context that is the root: rows = %s, want the root's name %q", got, want)
	}
}

const w13dTables = `apiVersion: v1
kind: ConfigMap
metadata:
  name: app-config
data:
  ORDERS_URL: "http://orders:8080"
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: wr-scheduling-config
data:
  PATIENTS_BASE_URL: "http://wr-patients:8081"
  NOTIFICATIONS_BASE_URL: "http://wr-notifications:8088"
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: orphan-settings
data:
  CLINICAL_HOST: "wr-patients"
`

const w13dWorkload = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
spec:
  template:
    spec:
      containers:
        - name: app
          image: acme/app:1
          envFrom:
            - configMapRef:
                name: app-config
`

const w13dCompose = "services:\n  wr-scheduling:\n    image: acme/wr-scheduling:1\n  wr-clinicians:\n    image: acme/wr-clinicians:1\n"

// D2: three config maps in one file: one a workload references, one named for a declared unit, one named for
// nothing. The rows are the workload's, the unit's (with a ledger entry for the table) and the file's.
func TestW13d_ConfigMapNamedForAUnitIsTheUnitsTable(t *testing.T) {
	tab, _ := w13dTab(t, map[string]string{"k8s/cm.yaml": w13dTables, "k8s/dep.yaml": w13dWorkload, "docker-compose.yml": w13dCompose})
	got := strings.Join(w13dRowUnits(tab), ",")
	want := "CLINICAL_HOST=,NOTIFICATIONS_BASE_URL=wr-scheduling,ORDERS_URL=app,PATIENTS_BASE_URL=wr-scheduling"
	if got != want {
		t.Errorf("rows = %s\nwant   %s", got, want)
	}
	for _, b := range tab.Bindings {
		switch b.Var {
		case "CLINICAL_HOST":
			if !b.NoUnit {
				t.Errorf("a table named for nothing keeps its rows on the file: %+v", b)
			}
		default:
			if b.NoUnit {
				t.Errorf("%s: a unit's row is no row of an address table: %+v", b.Var, b)
			}
			if b.UnitSite.Line <= 0 {
				t.Errorf("%s: the row says nowhere the unit is named: %+v", b.Var, b)
			}
		}
	}
	if len(tab.NamedTables) != 1 {
		t.Fatalf("named tables = %+v, want exactly wr-scheduling-config", tab.NamedTables)
	}
	nt := tab.NamedTables[0]
	if nt.Table != "wr-scheduling-config" || nt.Unit != "wr-scheduling" || nt.File != "k8s/cm.yaml" || nt.Line != 11 {
		t.Errorf("named table = %+v", nt)
	}
	// the values the table gives are the unit's environment too, as if the unit pulled the table in
	if v := tab.DeployEnvValuesOf("wr-scheduling", nil, "PATIENTS_BASE_URL"); len(v) != 1 || v[0] != "http://wr-patients:8081" {
		t.Errorf("the unit's environment lacks the table's value: %v", v)
	}
	if v := tab.DeployEnvValuesOf("wr-clinicians", nil, "CLINICAL_HOST"); len(v) != 0 {
		t.Errorf("a table named for nothing gave a unit a value: %v", v)
	}
}

// D2: the name is cut at -, _ and . and trailing role words go; the match is by words, not by letters.
func TestW13d_ConfigMapNameLosesTrailingRoleWords(t *testing.T) {
	for name, wantUnit := range map[string]string{
		"wr-scheduling-config":     "wr-scheduling",
		"wr_scheduling.config":     "wr-scheduling",
		"wr-scheduling-env-config": "wr-scheduling",
		"wr-scheduling":            "wr-scheduling",
		"Wr-Scheduling-Settings":   "wr-scheduling",
		"wr-scheduling-api-config": "", // api is a word of the name, not a role word: no such unit
		"wr-sched-config":          "",
		"wr-schedulingconfig":      "",
	} {
		tab, _ := w13dTab(t, map[string]string{
			"k8s/cm.yaml":        "kind: ConfigMap\nmetadata:\n  name: " + name + "\ndata:\n  PATIENTS_BASE_URL: \"http://wr-patients:8081\"\n",
			"docker-compose.yml": w13dCompose,
		})
		got := ""
		if len(tab.Bindings) == 1 {
			got = tab.Bindings[0].Unit
		}
		if got != wantUnit {
			t.Errorf("table %q: unit = %q, want %q", name, got, wantUnit)
		}
	}
}

// D2: a name that fits two declared units leaves the rows on the file.
func TestW13d_ConfigMapThatFitsTwoUnitsStaysOnTheFile(t *testing.T) {
	tab, _ := w13dTab(t, map[string]string{
		"k8s/cm.yaml":        "kind: ConfigMap\nmetadata:\n  name: wr-scheduling-config\ndata:\n  PATIENTS_BASE_URL: \"http://wr-patients:8081\"\n",
		"docker-compose.yml": "services:\n  wr-scheduling:\n    image: acme/wr-scheduling:1\n  wr-scheduling-config:\n    image: acme/wr-scheduling-config:1\n",
	})
	if got := w13dRowUnits(tab); len(got) != 1 || got[0] != "PATIENTS_BASE_URL=" || !tab.Bindings[0].NoUnit {
		t.Errorf("rows = %v, want the one row on the file", got)
	}
	if len(tab.NamedTables) != 0 {
		t.Errorf("named tables = %+v", tab.NamedTables)
	}
	// two declarations of the same unit are one unit
	tab, _ = w13dTab(t, map[string]string{
		"k8s/cm.yaml":        "kind: ConfigMap\nmetadata:\n  name: wr-scheduling-config\ndata:\n  PATIENTS_BASE_URL: \"http://wr-patients:8081\"\n",
		"k8s/dep.yaml":       "kind: Deployment\nmetadata:\n  name: wr-scheduling\nspec:\n  template:\n    spec:\n      containers:\n        - name: s\n          image: acme/wr-scheduling:1\n",
		"docker-compose.yml": "services:\n  wr-scheduling:\n    image: acme/wr-scheduling:1\n",
	})
	if got := w13dRowUnits(tab); len(got) != 1 || got[0] != "PATIENTS_BASE_URL=wr-scheduling" {
		t.Errorf("one unit declared twice: rows = %v", got)
	}
}

// D2: a table a workload references is never renamed by this, whatever its name says.
func TestW13d_ConfigMapAWorkloadReferencesIsNeverRenamed(t *testing.T) {
	tab, _ := w13dTab(t, map[string]string{
		"k8s/cm.yaml":        "kind: ConfigMap\nmetadata:\n  name: wr-scheduling-config\ndata:\n  PATIENTS_BASE_URL: \"http://wr-patients:8081\"\n",
		"k8s/dep.yaml":       "kind: Deployment\nmetadata:\n  name: web\nspec:\n  template:\n    spec:\n      containers:\n        - name: web\n          image: acme/web\n          envFrom:\n            - configMapRef:\n                name: wr-scheduling-config\n",
		"docker-compose.yml": w13dCompose,
	})
	if got := w13dRowUnits(tab); len(got) != 1 || got[0] != "PATIENTS_BASE_URL=web" {
		t.Errorf("rows = %v, want the workload's", got)
	}
	if len(tab.NamedTables) != 0 {
		t.Errorf("named tables = %+v", tab.NamedTables)
	}
}

// D3: the environment a document states about itself: a namespace that ends with an environment name, when the
// path states none.
func TestW13d_NamespaceStatesTheEnvironmentWhenThePathDoesNot(t *testing.T) {
	cm := func(ns string) string {
		meta := "  name: urls\n"
		if ns != "" {
			meta += "  namespace: " + ns + "\n"
		}
		return "kind: ConfigMap\nmetadata:\n" + meta + "data:\n  ORDERS_URL: \"http://orders:8080\"\n"
	}
	env := func(files map[string]string) string {
		tab, _ := w13dTab(t, files)
		if len(tab.Bindings) != 1 {
			t.Fatalf("bindings = %+v", tab.Bindings)
		}
		return tab.Bindings[0].Env
	}
	for name, c := range map[string]struct{ file, ns, want string }{
		"acme-prod":                      {"k8s/cm.yaml", "acme-prod", "prod"},
		"acme_staging":                   {"k8s/cm.yaml", "acme_staging", "staging"},
		"acme.production":                {"k8s/cm.yaml", "acme.production", "production"},
		"the word alone":                 {"k8s/cm.yaml", "prod", "prod"},
		"a path that states one wins":    {"k8s/overlays/staging/cm.yaml", "acme-prod", "staging"},
		"a path with a file stem wins":   {"k8s/values-dev.yaml", "acme-prod", "dev"},
		"no environment word":            {"k8s/cm.yaml", "acme", "base"},
		"the word is not the last":       {"k8s/cm.yaml", "prod-eu", "base"},
		"a word that only ends a name":   {"k8s/cm.yaml", "acmeprod", "base"},
		"no namespace":                   {"k8s/cm.yaml", "", "base"},
		"a directory of the path states": {"k8s/prod/cm.yaml", "acme-staging", "prod"},
	} {
		if got := env(map[string]string{c.file: cm(c.ns)}); got != c.want {
			t.Errorf("%s: environment = %q, want %q", name, got, c.want)
		}
	}
	// every object of a file speaks for itself
	tab, _ := w13dTab(t, map[string]string{"k8s/cm.yaml": cm("acme-prod") + "---\n" + strings.Replace(cm("acme-qa"), "name: urls", "name: other", 1)})
	var envs []string
	for _, b := range tab.Bindings {
		envs = append(envs, b.Env)
	}
	sort.Strings(envs)
	if strings.Join(envs, ",") != "prod,qa" {
		t.Errorf("environments of two objects = %v", envs)
	}
	// a workload says its environment the same way
	tab, _ = w13dTab(t, map[string]string{"k8s/dep.yaml": "kind: Deployment\nmetadata:\n  name: web\n  namespace: acme-staging\nspec:\n  template:\n    spec:\n      containers:\n        - name: web\n          image: acme/web\n          env:\n            - name: ORDERS_URL\n              value: http://orders:8080\n"})
	if len(tab.Bindings) != 1 || tab.Bindings[0].Env != "staging" || tab.Bindings[0].Unit != "web" {
		t.Errorf("workload rows = %+v", tab.Bindings)
	}
}
