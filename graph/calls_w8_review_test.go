package graph

import "testing"

// Negatives of the W8 review (items 1.1-1.5): shapes the first W8 pass read as requests, as dead
// code or as forwarding although the code does none of it. Every case runs with the shipped lexicon
// and with the callee-name lists emptied, and asserts the exact sites.

// ledgerHas says the graph's ledger holds a row with the code.
func ledgerHas(g *Graph, code string) bool {
	for _, d := range g.ledger.Rows() {
		if d.Code == code {
			return true
		}
	}
	return false
}

// withRouteModel gives the graph the route model the scan would have read and forgets what was
// read before it, so the sites are read again with the model in place.
func withRouteModel(g *Graph, m *RouteModel) {
	g.domainConfig.RouteModel = m
	g.ledger = NewLedger()
	g.siteDone, g.derived, g.siteCache = false, nil, nil
}

// K2: a connection string, a broker URL or a name nothing binds to an http(s) address is no request
// address, however the call that receives it is named.
func TestCallsW8_FlowSinkIgnoresConnections(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		cases := map[string][2]string{
			"mongoose":  {"a.js", "import mongoose from 'mongoose';\nexport async function boot() {\n  const conn = await mongoose.connect(process.env.MONGO_URL);\n  return conn;\n}\n"},
			"amqp":      {"a.js", "const amqp = require('amqplib');\nconst config = require('./config');\nasync function boot() {\n  const c = await amqp.connect(config.rabbitUrl);\n  return c;\n}\n"},
			"redis-py":  {"a.py", "import os\nimport redis\n\ndef r():\n    return redis.from_url(os.environ['REDIS_URL'])\n"},
			"psycopg":   {"a.py", "import os\nimport psycopg\n\ndef a():\n    return psycopg.connect(os.environ['DATABASE_URL'])\n"},
			"sql.Open":  {"a.go", "package c\n\nimport (\"database/sql\"; \"os\")\n\nfunc a() (*sql.DB, error) {\n\treturn sql.Open(\"postgres\", os.Getenv(\"DATABASE_URL\"))\n}\n"},
			"discarded": {"a.py", "import netx\nimport log\n\ndef a():\n    log.info(\"https://data.acme.io/v1/items\")\n    netx.warn(\"https://data.acme.io/v1/items\")\n"},
		}
		for name, c := range cases {
			g, sites := sitesOf(t, map[string]string{c[0]: c[1]}, c[0])
			if got := siteLines(sites); got != "" {
				t.Errorf("%s: read as a request: %s", name, got)
			}
			_ = g
		}
	})
}

// K2: the same call is a sink when the repository binds the variable to an http(s) address.
func TestCallsW8_FlowSinkTakesBoundHTTPAddresses(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "const netx = require('netx');\nasync function a() {\n  const r = await netx.pull(process.env.ORDERS_URL);\n  return r;\n}\nasync function b() {\n  const r = await netx.pull(process.env.QUEUE_URL);\n  return r;\n}\n"
		g, _ := sitesOf(t, map[string]string{"a.js": src}, "a.js")
		g.domainConfig.Add("ORDERS_URL", "https://orders.acme.io", ".env")
		g.domainConfig.Add("QUEUE_URL", "amqp://mq.acme.io:5672", ".env")
		g.ledger = NewLedger()
		g.siteDone, g.derived, g.siteCache = false, nil, nil
		wantSites(t, g.allSites("a.js"), "3  ORDERS_URL")
		if !ledgerHas(g, CodeCallFlowNotHTTP) {
			t.Errorf("a value that is no http(s) address leaves a %s row", CodeCallFlowNotHTTP)
		}
	})
}

// K1: a route definition (an object with a path and a method) is not a request object: not when it
// holds a handler, and not when the route pass holds the call it is given to as a registration.
func TestCallsW8_RouteDefinitionIsNoRequestObject(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		inline := "const Quay = require('@quay/core');\nconst server = Quay.server({ port: 3000 });\nserver.route({ method: 'GET', path: '/users', handler: (req, h) => 'ok' });\nserver.route({ method: 'POST', path: '/users', handler() { return 1; } });\n"
		_, sites := sitesOf(t, map[string]string{"a.js": inline}, "a.js")
		wantSites(t, sites)

		named := "const Quay = require('@quay/core');\nconst server = Quay.server({ port: 3000 });\nfunction list(req, h) { return 'ok'; }\nserver.route({ method: 'GET', path: '/users', handler: list });\n"
		_, sites = sitesOf(t, map[string]string{"a.js": named}, "a.js")
		wantSites(t, sites)

		// the handler comes from another file: only the route pass knows the call is a registration
		held := "const Quay = require('@quay/core');\nconst server = Quay.server({ port: 3000 });\nserver.route({ method: 'GET', path: '/users', handler: h });\n"
		g, _ := sitesOf(t, map[string]string{"a.js": held}, "a.js")
		withRouteModel(g, &RouteModel{Nodes: []RouteNode{{File: "a.js", Kind: "var", Name: "server"}},
			Sites: []RouteSite{{File: "a.js", Line: 3, Node: 0, Registrar: "route", Verbs: []string{"GET"}}}})
		wantSites(t, g.allSites("a.js"))

		cfg := "function setup(app) {\n  const r = { path: '/users', method: 'POST' };\n  return app.add(r);\n}\n"
		g, _ = sitesOf(t, map[string]string{"a.js": cfg}, "a.js")
		withRouteModel(g, &RouteModel{Nodes: []RouteNode{{File: "a.js", Kind: "func", Name: "setup"}},
			Sites: []RouteSite{{File: "a.js", Line: 3, Node: 0, Registrar: "add", Verbs: []string{"POST"}}}})
		wantSites(t, g.allSites("a.js"))

		// the same object given to a call nothing registers is a request
		sent := "function go(box) {\n  const r = { path: '/users', method: 'POST' };\n  return box.ship(r);\n}\n"
		_, sites = sitesOf(t, map[string]string{"a.js": sent}, "a.js")
		wantSites(t, sites, "3 POST /users")
	})
}

// K5: a name some function assigns is no constant; continue and break end a loop body, not the function.
func TestCallsW8_DeadBranchNegatives(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		js := "let ready = false;\nexport function init() {\n  ready = true;\n}\nexport async function f() {\n  if (!ready) return;\n  return http.get('https://x.acme.io/live');\n}\n"
		_, sites := sitesOf(t, map[string]string{"a.js": js}, "a.js")
		wantSites(t, sites, "7 GET https://x.acme.io/live")

		py := "import requests\nON = False\n\ndef f(xs):\n    for x in xs:\n        if not ON:\n            continue\n        print(x)\n    return requests.get('https://x.acme.io/after-loop')\n"
		_, sites = sitesOf(t, map[string]string{"a.py": py}, "a.py")
		wantSites(t, sites, "9 GET https://x.acme.io/after-loop")

		glob := "import requests\nON = False\n\ndef enable():\n    global ON\n    ON = True\n\ndef f():\n    if not ON:\n        return None\n    return requests.get('https://x.acme.io/maybe')\n"
		_, sites = sitesOf(t, map[string]string{"a.py": glob}, "a.py")
		wantSites(t, sites, "11 GET https://x.acme.io/maybe")
	})
}

// K4: a handler that calls out with the read of a named route parameter makes an ordinary call.
func TestCallsW8_NamedParamReadIsNoForwarding(t *testing.T) {
	eachLexicon(t, func(t *testing.T) {
		src := "package c\n\nimport \"example.com/netx\"\n\nfunc routes(r *Router) {\n\tr.Get(\"/users/:id\", func(c *Ctx) error {\n\t\t_, err := netx.Fetch(c, \"https://users.acme.io/v1/users/\"+c.Param(\"id\"))\n\t\treturn err\n\t})\n}\n"
		g, _ := sitesOf(t, map[string]string{"b.go": src}, "b.go")
		withRouteModel(g, &RouteModel{Nodes: []RouteNode{{File: "b.go", Kind: "func", Name: "routes"}},
			Sites: []RouteSite{{File: "b.go", Line: 6, Node: 0, Registrar: "Get", Verbs: []string{"GET"}, Local: &RoutePath{Text: "/users/:id"}}}})
		wantSites(t, g.allSites("b.go"), "7  https://users.acme.io/v1/users/{_}")
		if ledgerHas(g, CodeCallForward) || !ledgerHas(g, CodeCallForwardNamed) {
			t.Errorf("a named parameter read is no forwarding: want a %s row and no %s row", CodeCallForwardNamed, CodeCallForward)
		}

		// the route says nothing of its path: nothing shows the read to be the wildcard
		g, _ = sitesOf(t, map[string]string{"b.go": src}, "b.go")
		withRouteModel(g, &RouteModel{Nodes: []RouteNode{{File: "b.go", Kind: "func", Name: "routes"}},
			Sites: []RouteSite{{File: "b.go", Line: 6, Node: 0, Registrar: "Get", Verbs: []string{"GET"}}}})
		wantSites(t, g.allSites("b.go"), "7  https://users.acme.io/v1/users/{_}")

		// a function declared a few lines under a registration is not its handler
		near := "package c\n\nimport \"example.com/netx\"\n\nfunc routes(r *Router) {\n\tr.Get(\"/p/*\", other)\n}\nfunc helper(c *Ctx) error {\n\t_, err := netx.Fetch(c, \"https://users.acme.io/v1/\"+c.Param(\"rest\"))\n\treturn err\n}\n"
		g, _ = sitesOf(t, map[string]string{"b.go": near}, "b.go")
		withRouteModel(g, &RouteModel{Nodes: []RouteNode{{File: "b.go", Kind: "func", Name: "routes"}},
			Sites: []RouteSite{{File: "b.go", Line: 6, Node: 0, Registrar: "Get", Verbs: []string{"GET"}, Local: &RoutePath{Text: "/p/*"}}}})
		wantSites(t, g.allSites("b.go"), "9  https://users.acme.io/v1/{_}")
	})
}
