package graph

import (
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/internal/lexis"
	"github.com/alexdx2/chronicle-core/store"
)

// Calls the config pass alone could not place, read through the value
// resolver: one row per mechanism, across language families.
func TestValues_CallTargets(t *testing.T) {
	type tc struct {
		name   string
		files  map[string]string
		file   string
		target string
		method string
		host   string // name of the external system the call lands on
		meta   string // substring of the CALLS_SERVICE metadata
	}
	cases := []tc{
		{name: "env read through an exported config object (TS)", file: "src/clients/pricing.ts",
			files: map[string]string{
				"src/config.ts":          "function required(name: string): string {\n  const v = process.env[name];\n  return v;\n}\nexport const config = { pricingUrl: required('PRICING_URL') };\n",
				"src/clients/pricing.ts": "import { config } from '../config.js';\nexport function getQuote(id: string) {\n  return apiFetch(config.pricingUrl, `/v1/quotes/${encodeURIComponent(id)}`);\n}\n",
			},
			target: "${config.pricingUrl}/v1/quotes/${id}", method: "GET", host: "pricing"},
		{name: "constructor parameter filled by the caller (TS)", file: "src/clients/v2.ts",
			files: map[string]string{
				"src/clients/v2.ts": "export class V2 {\n  private baseUrl: string;\n  constructor(baseUrl: string) {\n    this.baseUrl = baseUrl.replace(/\\/+$/, \"\");\n  }\n  async get(id: string) {\n    return fetch(`${this.baseUrl}/api/v2/damages/${encodeURIComponent(id)}`);\n  }\n}\n",
				"src/server.ts":     "import { V2 } from './clients/v2.js';\nimport { loadConfig } from './config.js';\nconst config = loadConfig();\nconst v2 = new V2(config.damageUrl);\n",
				"src/config.ts":     "export function loadConfig(env = process.env) {\n  const raw = env.DAMAGE_URL?.trim();\n  return { damageUrl: raw.replace(/x/, '') };\n}\n",
			},
			target: "${this.baseUrl}/api/v2/damages/${encodeURIComponent(id)}", method: "GET", host: "damage"},
		{name: "computed host kept as a pattern (Python)", file: "src/sensors_client.py",
			files: map[string]string{
				"src/sensors_client.py": "import httpx\n\ndef get_sensor(tenant, sensor_id):\n    url = f\"https://{tenant.region}.sensors.larkspur.internal/v3/sensors/{sensor_id}\"\n    return httpx.get(url)\n",
			},
			target: "https://{tenant.region}.sensors.larkspur.internal/v3/sensors/{sensor_id}", method: "GET", host: "sensors-larkspur-internal", meta: "host_pattern"},
		{name: "join of segments spelled without a slash (Go)", file: "internal/client/dispatch.go",
			files: map[string]string{
				"internal/client/dispatch.go": "package client\n\nfunc (c *D) Assign(jobID string) error {\n\ttarget, _ := url.JoinPath(c.cfg.DispatchURL, \"api/v1/jobs\", jobID, \"assign\")\n\treq, _ := http.NewRequest(http.MethodPost, target, nil)\n\t_, err := c.http.Do(req)\n\treturn err\n}\n",
			},
			target: "DISPATCH_URL/api/v1/jobs/{jobID}/assign", method: "POST", host: "dispatch"},
		{name: "ruby interpolation with an env default (Ruby)", file: "lib/garage_client.rb",
			files: map[string]string{
				"lib/garage_client.rb": "class GarageClient\n  BASE = ENV.fetch(\"GARAGE_URL\")\n  def find(id)\n    conn.get(\"#{BASE}/api/v1/repairs/#{id}\")\n  end\nend\n",
			},
			target: "#{BASE}/api/v1/repairs/#{id}", method: "GET", host: "garage"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			writeTree(t, c.files)
			idx := &CodeIndex{}
			types := NewIndexTypes()
			for p, s := range c.files {
				idx.AddFile(lexis.Scan(p, []byte(s), nil), types)
			}
			idx.Finish(types)
			cfg := &ConfigHosts{Code: idx}
			_, s, _ := resolveFiles(t, cfg, srcFacts{c.file, []Fact{
				{Kind: "http_call", From: "Client", FromType: "provider", Target: c.target, Method: c.method},
			}})
			var found bool
			for _, k := range activeEdgesOf(t, s, "CALLS_SERVICE") {
				if strings.HasSuffix(k, ":"+c.host) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no CALLS_SERVICE to %q: %v", c.host, activeEdgesOf(t, s, "CALLS_SERVICE"))
			}
			if c.meta != "" {
				edges, _ := s.ListEdges(store.EdgeFilter{EdgeType: "CALLS_SERVICE"})
				ok := false
				for _, e := range edges {
					if strings.Contains(e.Metadata, c.meta) {
						ok = true
					}
				}
				if !ok {
					t.Errorf("no CALLS_SERVICE edge with %q in its metadata", c.meta)
				}
			}
		})
	}
}

// The anchor of a call that joins segments finds the string that spells them
// without the leading slash.
func TestLiteralStrings_JoinedSegmentsWithoutLeadingSlash(t *testing.T) {
	src := "package c\n\nfunc F(jobID string) {\n\ttarget, _ := url.JoinPath(base, \"api/v1/jobs\", jobID, \"assign\")\n}\n"
	g := &Graph{}
	fs := &fileSites{file: "a.go", f: lexis.Scan("a.go", []byte(src), nil)}
	lits := g.literalStrings(fs, Fact{Kind: "http_call", Target: "/api/v1/jobs/{jobID}/assign"}, "/api/v1/jobs/{jobID}/assign")
	if len(lits) == 0 || lits[0].Line != 4 || lits[0].Text != "api/v1/jobs" {
		t.Errorf("literal strings = %+v, want api/v1/jobs on line 4", lits)
	}
}

// A path with an unknown piece is a pattern, never a dropped call.
func TestAddress_PathPatternOfUnknownPiece(t *testing.T) {
	a := litValue("http://svc/admin-api/v1/{?}/x").Address()
	if got := a.PathPattern(); got != "/admin-api/v1/**/x" {
		t.Errorf("pattern = %q", got)
	}
}
