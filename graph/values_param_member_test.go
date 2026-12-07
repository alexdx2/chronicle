package graph

import "testing"

// A member of a parameter is what the construction sites say (spec W7 B2, params rule).
func TestCallSites_ParamMembers(t *testing.T) {
	files := map[string]string{
		"src/client.ts": "export function makeClient(options: Opts) {\n  const root = `${options.baseUrl.replace(/\\/$/, '')}/api/orgs`\n  return { get: (id: string) => fetch(`${root}/${id}`) }\n}\n",
		"src/widget.ts": "export class Widget {\n  constructor(private options: { baseUrl: string }) {}\n  async req(path: string) { return fetch(`${this.options.baseUrl}${path}`) }\n}\n",
		"src/app.ts":    "import { makeClient } from './client'\nimport { Widget } from './widget'\nexport const c = makeClient({ baseUrl: 'https://orgs.acme.io' })\nexport const w = new Widget({ baseUrl: process.env.WIDGET_URL })\n",
	}
	_, sites := sitesOf(t, files, "src/client.ts")
	if got := siteLines(sites); got != "3 GET https://orgs.acme.io/api/orgs/{id}" {
		t.Errorf("object parameter: %q", got)
	}
	_, sites = sitesOf(t, files, "src/widget.ts")
	if got := siteLines(sites); got != "3 GET WIDGET_URL{path}" && got != "3 GET ${WIDGET_URL}{path}" {
		t.Errorf("constructor parameter kept as a field: %q", got)
	}

	t.Run("the sites disagree: the member stays a parameter", func(t *testing.T) {
		f := map[string]string{
			"src/client.ts": files["src/client.ts"],
			"src/a.ts":      "import { makeClient } from './client'\nexport const a = makeClient({ baseUrl: 'https://a.acme.io' })\n",
			"src/b.ts":      "import { makeClient } from './client'\nexport const b = makeClient({ baseUrl: 'https://b.acme.io' })\n",
		}
		_, sites := sitesOf(t, f, "src/client.ts")
		if got := siteLines(sites); got == "3 GET https://a.acme.io/api/orgs/{id}" || got == "3 GET https://b.acme.io/api/orgs/{id}" {
			t.Errorf("two different bases must not be guessed: %q", got)
		}
	})

	t.Run("an accessor parameter: the member of what it returns", func(t *testing.T) {
		f := map[string]string{
			"src/auth.ts": "export function makeAuth(cfg: () => Cfg) {\n  return { tok: () => fetch(`${cfg().issuer}api/token`) }\n}\n",
			"src/app.ts":  "import { makeAuth } from './auth'\nexport const a = makeAuth(() => ({ issuer: 'https://auth.acme.io/' }))\n",
		}
		_, sites := sitesOf(t, f, "src/auth.ts")
		if got := siteLines(sites); got != "2 GET https://auth.acme.io/api/token" {
			t.Errorf("accessor: %q", got)
		}
	})
}
