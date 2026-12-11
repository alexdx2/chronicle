package addrname

import "testing"

// W13b part 4, C1: the environment of a file of the repository's own. A source file states none, an
// extension is never an environment, the type of a document is not a word of its name.
func TestW13m_EnvOfOwnFile(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		// the paths part 2 got wrong: the extension read as an environment
		{"src/config.rs", "base"},
		{"apps/portal-bff/src/config.ts", "base"},
		{"bw_outage/config.py", "base"},
		{"lib/config.ml", "base"},
		// documents that state their environment in the name
		{"apps/clinic-web/.env.production", "prod"},
		{"config/prod.yaml", "prod"},
		{"config/prod.toml", "prod"},
		{"config/prod.env", "prod"},
		{"config/dev.env", "dev"},
		{"appsettings.Production.json", "prod"},
		{"src/main/resources/application-prod.yml", "prod"},
		{"config/gateway-prod.properties", "prod"},
		{"config/staging.env", "staging"},
		{"appsettings.Development.json", "dev"},
		// no environment in the name
		{"config/runtime.exs", "base"},
		{"config/settings.py", "base"},
		{".env", "base"},
		{"apps/api/.env", "base"},
		{"config/app.yaml", "base"},
		// the nearest directory that is an environment name
		{"config/prod/app.yaml", "prod"},
		{"envs-old/staging/config/app.json", "staging"},
		{"config/dev/prod/app.yaml", "prod"},
		// what the deployment rule gives: a kind word and one other word
		{"charts/api/values-blue.yaml", "blue"},
		{"deploy/envs/blue/app.yaml", "blue"},
	} {
		if got, note := EnvOfOwnFile(c.path); got != c.want || note != "" {
			t.Errorf("EnvOfOwnFile(%q) = %q (note %q), want %q", c.path, got, note, c.want)
		}
	}
}

// Two different environment names in one file name: base and a note, never a guess.
func TestW13m_EnvOfOwnFileTwoNamesIsBase(t *testing.T) {
	for _, p := range []string{"config/prod-staging.yaml", ".env.production.local", "appsettings.Development.Production.json"} {
		got, note := EnvOfOwnFile(p)
		if got != "base" || note == "" {
			t.Errorf("EnvOfOwnFile(%q) = %q, note %q: want base and a note", p, got, note)
		}
	}
	// one environment spelled twice is one environment
	if got, note := EnvOfOwnFile("config/prod.production.yaml"); got != "prod" || note != "" {
		t.Errorf("prod.production.yaml = %q %q", got, note)
	}
}

// The environment of a deployment path is what it is today.
func TestW13m_EnvOfPathOfDeploymentFormsIsUnchanged(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"deploy/overlays/prod/kustomization.yaml", "prod"},
		{"deploy/envs/staging.yaml", "staging"},
		{"k8s/prod/values.yaml", "prod"},
		{"charts/api/values-prod.yaml", "prod"},
		{"docker-compose.override.yml", "local"},
		{"helm/values-production.yaml", "production"},
		{"infra/prod.tfvars", "base"},
		{"deploy/dev/app.yaml", "dev"},
		{"deploy/app.yaml", "base"},
		{"deploy/environments/qa/.env", "qa"},
	} {
		if got := EnvOfPath(c.path); got != c.want {
			t.Errorf("EnvOfPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestW13m_ExampleFile(t *testing.T) {
	for p, want := range map[string]bool{
		".env.example": true, "config/prod.env.sample": true, "config/app.template.yaml": true, ".env.dist": true,
		"config/prod.env": false, ".env.production": false, "config/examples/prod.env": false,
	} {
		if got := ExampleFile(p); got != want {
			t.Errorf("ExampleFile(%q) = %v, want %v", p, got, want)
		}
	}
}

// A wildcard host is where a server listens, the address of nothing; a host beside it is an address.
func TestW13m_WildcardHostIsNoAddress(t *testing.T) {
	for _, v := range []string{"http://*:8080", "http://*", "https://*.example.com:8443/api"} {
		if target, ok := BindingTarget("LISTEN_URL", v); ok {
			t.Errorf("BindingTarget(%q) = %q, want no address", v, target)
		}
	}
	if target, ok := BindingTarget("ORDERS_URL", "http://orders:8080"); !ok || target != "orders" {
		t.Errorf("BindingTarget(http://orders:8080) = %q, %v", target, ok)
	}
}
