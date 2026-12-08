package lexis

import (
	"reflect"
	"sort"
	"testing"
)

func boundOf(t *testing.T, path, src string) map[string][]string {
	t.Helper()
	f := Scan(path, []byte(src), nil)
	out := map[string][]string{}
	for _, im := range f.Imports {
		b := append([]string{}, im.Bound...)
		sort.Strings(b)
		if im.Ambient {
			b = append(b, "<ambient>")
		}
		out[im.Path] = b
	}
	return out
}

// The names an import binds are read per family; a module that binds none and a family that makes imported names
// ambient is marked so.
func TestImportBoundNames(t *testing.T) {
	cases := []struct {
		name, path, src string
		want            map[string][]string
	}{
		{"go package name and alias", "a.go", "package a\n\nimport (\n\t\"github.com/nats-io/nats.go\"\n\tyaml \"gopkg.in/yaml.v3\"\n\t\"github.com/redis/go-redis/v9\"\n\t_ \"embed\"\n\t. \"strings\"\n)\n",
			map[string][]string{"github.com/nats-io/nats.go": {"nats"}, "gopkg.in/yaml.v3": {"yaml"}, "github.com/redis/go-redis/v9": {"redis"}, "embed": nil, "strings": {"<ambient>"}}},
		{"js forms", "a.ts", "import a, { b as c, d } from 'm1'\nimport * as ns from 'm2'\nimport 'side-effect'\nconst k = require('m3')\nconst { p, q: r } = require('m4')\n",
			map[string][]string{"m1": {"a", "c", "d"}, "m2": {"ns"}, "side-effect": nil, "m3": {"k"}, "m4": {"p", "r"}}},
		{"python forms", "a.py", "import pika\nimport a.b.c\nimport x.y as z\nfrom m import p, q as w\nfrom wild import *\n",
			map[string][]string{"pika": {"pika"}, "a.b.c": {"a"}, "x.y": {"z"}, "m": {"p", "w"}, "wild": {"<ambient>"}}},
		{"java", "A.java", "import org.acme.kafka.core.KafkaTemplate;\nimport org.acme.util.*;\n",
			map[string][]string{"org.acme.kafka.core.KafkaTemplate": {"KafkaTemplate"}, "org.acme.util.*": {"<ambient>"}}},
		{"csharp namespace", "A.cs", "using Acme.Kafka;\nusing K = Acme.Other;\n",
			map[string][]string{"Acme.Kafka": {"<ambient>"}, "Acme.Other": {"K"}}},
		{"ruby require", "a.rb", "require \"sidekiq\"\n", map[string][]string{"sidekiq": {"<ambient>"}}},
	}
	for _, c := range cases {
		got := boundOf(t, c.path, c.src)
		for p, w := range c.want {
			if !reflect.DeepEqual(append([]string{}, got[p]...), append([]string{}, w...)) && !(len(got[p]) == 0 && len(w) == 0) {
				t.Errorf("%s: import %q binds %v, want %v", c.name, p, got[p], w)
			}
		}
	}
}

// A multi-assign binds every name of its left side; a destructuring pattern binds its locals.
func TestMultiAssignBindsEveryName(t *testing.T) {
	names := func(path, src string) []string {
		f := Scan(path, []byte(src), nil)
		var out []string
		for _, a := range f.Assigns {
			out = append(out, a.Name)
		}
		sort.Strings(out)
		return out
	}
	for _, c := range []struct {
		name, path, src string
		want            []string
	}{
		{"go", "a.go", "package a\n\nfunc f() {\n\tnc, err := dial(\"x\")\n\tc, _ := dial(\"y\")\n}\n", []string{"c", "err", "nc"}},
		{"python", "a.py", "a, b = pair()\n", []string{"a", "b"}},
		{"java generic stays one", "A.java", "class A {\n  void f() {\n    Map<String, Integer> m = build();\n  }\n}\n", []string{"m"}},
		{"js destructuring", "a.ts", "const { x, y: z } = make()\nconst [p, q] = pair()\n", []string{"p", "q", "x", "z"}},
	} {
		if got := names(c.path, c.src); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: assigns %v, want %v", c.name, got, c.want)
		}
	}
}
