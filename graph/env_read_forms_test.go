package graph

import (
	"strings"
	"testing"
)

// envReadForms is the one table of what counts as a read of the env variable
// ORDERS_URL. ClassifyCallBase (the config classifier) and the address parser
// behind the resolver are both tested against it, so they cannot disagree.
var envReadForms = []struct {
	form string
	env  bool
}{
	// env accessors
	{"process.env.ORDERS_URL", true},
	{"process.env['ORDERS_URL']", true},
	{`process.env["ORDERS_URL"]`, true},
	{"import.meta.env.ORDERS_URL", true},
	{`os.environ["ORDERS_URL"]`, true},
	{`os.environ.get("ORDERS_URL")`, true},
	{`os.environ.get("ORDERS_URL", "http://localhost:3000")`, true},
	{`os.getenv("ORDERS_URL")`, true},
	{`os.getenv("ORDERS_URL", "http://localhost:3000")`, true},
	{`System.getenv("ORDERS_URL")`, true},
	{`Environment.GetEnvironmentVariable("ORDERS_URL")`, true},
	{"env('ORDERS_URL')", true},
	{"env('ORDERS_URL', 'http://localhost:3000')", true},
	{`getenv("ORDERS_URL")`, true},
	{`os.Getenv("ORDERS_URL")`, true},
	{`ENV["ORDERS_URL"]`, true},
	{`ENV.fetch("ORDERS_URL")`, true},
	{`ENV.fetch("ORDERS_URL", "http://localhost:3000")`, true},
	// config-service getters with an UPPER_SNAKE name
	{"config.get('ORDERS_URL')", true},
	{"config.get(ORDERS_URL)", true},
	{"this.config.get('ORDERS_URL')", true},
	{"configService.get('ORDERS_URL')", true},
	{"this.configService.get<string>('ORDERS_URL')", true},
	{"this.configService.getOrThrow<string>('ORDERS_URL')", true},
	{"configService.getOrThrow('ORDERS_URL')", true},
	{"cfg.get('ORDERS_URL', 'http://localhost:3000')", true},
	{`settings.get("ORDERS_URL")`, true},
	// value-preserving wrappers around a read
	{"String(process.env.ORDERS_URL)", true},
	{"new URL(process.env.ORDERS_URL)", true},
	{"new URL(process.env.ORDERS_URL).origin", true},
	{"new URL(process.env.ORDERS_URL).href", true},
	{"new URL(process.env.ORDERS_URL).toString()", true},
	{"process.env.ORDERS_URL.toString()", true},
	{"process.env.ORDERS_URL.trim()", true},
	{`process.env.ORDERS_URL.replace(/\/$/, '')`, true},
	{"encodeURI(process.env.ORDERS_URL)", true},
	{"`${process.env.ORDERS_URL}`", true},
	{"String(this.configService.get<string>('ORDERS_URL'))", true},
	{"new URL(config.get('ORDERS_URL')).origin", true},
	{"String(new URL(process.env.ORDERS_URL).origin)", true},
	// any other callee is not an env read
	{"redis.get(ORDERS_URL)", false},
	{"redis.get('ORDERS_URL')", false},
	{"cache.get('ORDERS_URL')", false},
	{"this.redis.get('ORDERS_URL')", false},
	{"localStorage.getItem('ORDERS_URL')", false},
	{"sessionStorage.getItem(ORDERS_URL)", false},
	{"Number(process.env.ORDERS_URL)", false},
	{"parseInt(process.env.ORDERS_URL)", false},
	{"parseInt(process.env.ORDERS_URL, 10)", false},
	{"JSON.parse(process.env.ORDERS_URL)", false},
	{"path.join(process.env.ORDERS_URL, 'a')", false},
	{"axios.get(process.env.ORDERS_URL)", false},
	{"fetch(process.env.ORDERS_URL)", false},
	{"encodeURIComponent(process.env.ORDERS_URL)", false},
	{"String(redis.get(ORDERS_URL))", false},
	{"String(Number(process.env.ORDERS_URL))", false},
	{"new URL('/a', process.env.ORDERS_URL)", false},
	{"new URL(process.env.ORDERS_URL, base)", false},
	{"myconfig.get('ORDERS_URL')", false},
	{"config.fetch('ORDERS_URL')", false},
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
