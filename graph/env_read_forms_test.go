package graph

import (
	"strings"
	"testing"
)

// envReadForms is the one table of what counts as a read of the env variable
// ORDERS_URL. ClassifyCallBase (the config classifier) and the address parser
// behind the resolver are both tested against it, so they cannot disagree.
//
// A row that is an env read may also say what the address keeps after the
// host (path, port); a row that is not may say it is glue: text that extends
// the host, so the target is a template and the classifier answers unknown.
var envReadForms = []struct {
	form string
	env  bool
	path string // env rows: the path the call keeps ("" = not checked)
	port bool   // env rows: the address has a port
	glue bool   // non-env rows: a template (the parser), unknown (the classifier)
}{
	// env accessors
	{form: "process.env.ORDERS_URL", env: true},
	{form: "process.env['ORDERS_URL']", env: true},
	{form: `process.env["ORDERS_URL"]`, env: true},
	{form: "import.meta.env.ORDERS_URL", env: true},
	{form: `os.environ["ORDERS_URL"]`, env: true},
	{form: `os.environ.get("ORDERS_URL")`, env: true},
	{form: `os.environ.get("ORDERS_URL", "http://localhost:3000")`, env: true},
	{form: `os.getenv("ORDERS_URL")`, env: true},
	{form: `os.getenv("ORDERS_URL", "http://localhost:3000")`, env: true},
	{form: `System.getenv("ORDERS_URL")`, env: true},
	{form: `Environment.GetEnvironmentVariable("ORDERS_URL")`, env: true},
	{form: "env('ORDERS_URL')", env: true},
	{form: "env('ORDERS_URL', 'http://localhost:3000')", env: true},
	{form: `getenv("ORDERS_URL")`, env: true},
	{form: `os.Getenv("ORDERS_URL")`, env: true},
	{form: `ENV["ORDERS_URL"]`, env: true},
	{form: `ENV.fetch("ORDERS_URL")`, env: true},
	{form: `ENV.fetch("ORDERS_URL", "http://localhost:3000")`, env: true},
	// config-service getters with an UPPER_SNAKE name
	{form: "config.get('ORDERS_URL')", env: true},
	{form: "config.get(ORDERS_URL)", env: true},
	{form: "this.config.get('ORDERS_URL')", env: true},
	{form: "configService.get('ORDERS_URL')", env: true},
	{form: "this.configService.get<string>('ORDERS_URL')", env: true},
	{form: "this.configService.getOrThrow<string>('ORDERS_URL')", env: true},
	{form: "configService.getOrThrow('ORDERS_URL')", env: true},
	{form: "cfg.get('ORDERS_URL', 'http://localhost:3000')", env: true},
	{form: `settings.get("ORDERS_URL")`, env: true},
	// value-preserving wrappers around a read
	{form: "String(process.env.ORDERS_URL)", env: true},
	{form: "new URL(process.env.ORDERS_URL)", env: true},
	{form: "new URL(process.env.ORDERS_URL).origin", env: true},
	{form: "new URL(process.env.ORDERS_URL).href", env: true},
	{form: "new URL(process.env.ORDERS_URL).toString()", env: true},
	{form: "process.env.ORDERS_URL.toString()", env: true},
	{form: "process.env.ORDERS_URL.trim()", env: true},
	{form: `process.env.ORDERS_URL.replace(/\/$/, '')`, env: true},
	{form: "encodeURI(process.env.ORDERS_URL)", env: true},
	{form: "`${process.env.ORDERS_URL}`", env: true},
	{form: "String(this.configService.get<string>('ORDERS_URL'))", env: true},
	{form: "new URL(config.get('ORDERS_URL')).origin", env: true},
	{form: "String(new URL(process.env.ORDERS_URL).origin)", env: true},
	// any other callee is not an env read
	{form: "redis.get(ORDERS_URL)", env: false},
	{form: "redis.get('ORDERS_URL')", env: false},
	{form: "cache.get('ORDERS_URL')", env: false},
	{form: "this.redis.get('ORDERS_URL')", env: false},
	{form: "localStorage.getItem('ORDERS_URL')", env: false},
	{form: "sessionStorage.getItem(ORDERS_URL)", env: false},
	{form: "Number(process.env.ORDERS_URL)", env: false},
	{form: "parseInt(process.env.ORDERS_URL)", env: false},
	{form: "parseInt(process.env.ORDERS_URL, 10)", env: false},
	{form: "JSON.parse(process.env.ORDERS_URL)", env: false},
	{form: "path.join(process.env.ORDERS_URL, 'a')", env: false},
	{form: "axios.get(process.env.ORDERS_URL)", env: false},
	{form: "fetch(process.env.ORDERS_URL)", env: false},
	{form: "encodeURIComponent(process.env.ORDERS_URL)", env: false},
	{form: "String(redis.get(ORDERS_URL))", env: false},
	{form: "String(Number(process.env.ORDERS_URL))", env: false},
	{form: "new URL('/a', process.env.ORDERS_URL)", env: false},
	{form: "new URL(process.env.ORDERS_URL, base)", env: false},
	{form: "myconfig.get('ORDERS_URL')", env: false},
	{form: "config.fetch('ORDERS_URL')", env: false},
	// `+` after one env read, the same with and without spaces around it:
	// a literal that starts a path, query or fragment is the call's path; a
	// literal ':' and whatever follows is the port; a bare identifier is a
	// path the code builds (base + path); a literal that starts with anything
	// else, or another env read, extends the host: a template.
	{form: `process.env.ORDERS_URL+'/v1'`, env: true, path: "/v1"},
	{form: `process.env.ORDERS_URL+'?page=2'`, env: true, path: "?page=2"},
	{form: `process.env.ORDERS_URL+'#top'`, env: true, path: "#top"},
	{form: `process.env.ORDERS_URL+':'+'8080'`, env: true, port: true},
	{form: `process.env.ORDERS_URL+':'+port`, env: true, port: true},
	{form: `process.env.ORDERS_URL+':'+process.env.ORDERS_PORT`, env: true, port: true},
	{form: `ORDERS_URL+':'+ORDERS_PORT`, env: true, port: true},
	{form: `process.env.ORDERS_URL+path`, env: true},
	{form: `process.env.ORDERS_URL+suffix`, env: true},
	{form: `process.env.ORDERS_URL+tenant`, env: true},
	{form: `process.env.ORDERS_URL+'v2'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL+'-x'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL+'.acme.com'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL+process.env.OTHER_URL`, env: false, glue: true},
	{form: `ORDERS_URL+OTHER_URL`, env: false, glue: true},
	{form: `process.env.ORDERS_URL + '/v1'`, env: true, path: "/v1"},
	{form: `process.env.ORDERS_URL + '?page=2'`, env: true, path: "?page=2"},
	{form: `process.env.ORDERS_URL + '#top'`, env: true, path: "#top"},
	{form: `process.env.ORDERS_URL + ':' + '8080'`, env: true, port: true},
	{form: `process.env.ORDERS_URL + ':' + port`, env: true, port: true},
	{form: `process.env.ORDERS_URL + ':' + process.env.ORDERS_PORT`, env: true, port: true},
	{form: `ORDERS_URL + ':' + ORDERS_PORT`, env: true, port: true},
	{form: `process.env.ORDERS_URL + path`, env: true},
	{form: `process.env.ORDERS_URL + suffix`, env: true},
	{form: `process.env.ORDERS_URL + tenant`, env: true},
	{form: `process.env.ORDERS_URL + 'v2'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL + '-x'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL + '.acme.com'`, env: false, glue: true},
	{form: `process.env.ORDERS_URL + process.env.OTHER_URL`, env: false, glue: true},
	{form: `ORDERS_URL + OTHER_URL`, env: false, glue: true},
	// a literal path, then identifiers or literals: the same path with and
	// without spaces (identifiers are appended as the segments they build)
	{form: `process.env.ORDERS_URL+'/v1/'+id`, env: true, path: "/v1/id"},
	{form: `process.env.ORDERS_URL + '/v1/' + id`, env: true, path: "/v1/id"},
	{form: `process.env.ORDERS_URL+'/v1/'+id+'/items'`, env: true, path: "/v1/id/items"},
	{form: `process.env.ORDERS_URL + '/v1/' + id + '/items'`, env: true, path: "/v1/id/items"},
	{form: `process.env.ORDERS_URL+':'+process.env.ORDERS_PORT+'/x'+id`, env: true, port: true, path: "/xid"},
	{form: `process.env.ORDERS_URL + ':' + process.env.ORDERS_PORT + '/x' + id`, env: true, port: true, path: "/xid"},
	// a config-service getter inside a template literal
	{form: "`${this.configService.get<string>('ORDERS_URL')}`", env: true},
	{form: "`${this.configService.get<string>('ORDERS_URL')}/v1`", env: true, path: "/v1"},
}

func TestClassifyCallBase_EnvReadForms(t *testing.T) {
	for _, c := range envReadForms {
		kind, key := ClassifyCallBase(c.form)
		if c.env && (kind != SymEnv || key != "ORDERS_URL") {
			t.Errorf("%s -> %v %q, want env ORDERS_URL", c.form, kind, key)
		}
		if !c.env && (kind == SymEnv || kind == SymConfig) {
			t.Errorf("%s -> %v %q, want no symbol: the callee is not an env or config accessor", c.form, kind, key)
		}
		if c.glue && kind != SymUnknown {
			t.Errorf("%s -> %v %q, want unknown: the text after the read extends the host", c.form, kind, key)
		}
	}
}

func TestCallAddress_EnvReadForms(t *testing.T) {
	for _, c := range envReadForms {
		a := callAddressOf(c.form)
		if c.env && (a.env != "ORDERS_URL" || a.bad != "" || a.template) {
			t.Errorf("%s -> env %q bad %q, want ORDERS_URL", c.form, a.env, a.bad)
		}
		if !c.env && a.env != "" {
			t.Errorf("%s -> env %q, want none", c.form, a.env)
		}
		if c.env && ((c.path != "" && a.path != c.path) || a.hasPort != c.port) {
			t.Errorf("%s -> path %q port %v, want path %q port %v", c.form, a.path, a.hasPort, c.path, c.port)
		}
		if c.glue && (!a.template || a.bad == "") {
			t.Errorf("%s -> template %v bad %q, want a template the parser refuses", c.form, a.template, a.bad)
		}
	}
}

// Through the resolver: an env read names the configured service, or the stem
// of the variable when config has no value; anything else mints no node and
// draws no arrow, config known or not.
func TestResolve_EnvReadForms(t *testing.T) {
	for _, c := range envReadForms {
		for _, withConfig := range []bool{true, false} {
			want, label := "", "config unknown"
			if withConfig {
				label = "config known"
			}
			if c.env {
				want = "orders"
				if withConfig {
					want = "order-engine"
				}
			}
			t.Run(c.form+"/"+label, func(t *testing.T) {
				got := probeCall(t, c.form, "await fetch("+c.form+")\n", withConfig, nil)
				if want == "" {
					if len(got.externals) != 0 || len(got.calls) != 0 {
						t.Errorf("externals %v, calls %v; want none", got.externals, got.calls)
					}
					return
				}
				if strings.Join(got.externals, ",") != want || len(got.calls) != 1 {
					t.Errorf("externals %v, calls %v; want one node %q with one arrow", got.externals, got.calls, want)
				}
			})
		}
	}
}

// A dotted key path given to a config getter is a config key, not an env read.
func TestClassifyCallBase_ConfigGetterWithAKeyPath(t *testing.T) {
	for _, in := range []string{"config.get('pricing.url')", "this.configService.get<string>('pricing.url')"} {
		if kind, key := ClassifyCallBase(in); kind == SymEnv {
			t.Errorf("%s -> env %q, want a config key or nothing", in, key)
		}
		if a := callAddressOf(in); a.env != "" {
			t.Errorf("%s -> address env %q, want none", in, a.env)
		}
	}
}
