package deps

import (
	"path/filepath"
	"regexp"
	"strings"
)

// mix reads an Elixir mix.exs: the OTP application (`app: :notify`) it
// publishes and the {:name, "~> 1.0"} entries of its deps list. A Phoenix or
// Plug server is an application; Broadway, Oban or Quantum make it a worker.
// An umbrella root (apps_path) names no app and publishes nothing.
type mix struct{}

func (mix) matches(p string) bool { return base(p) == "mix.exs" }

var (
	mixAppRe  = regexp.MustCompile(`\bapp:\s*:(\w+)`)
	mixDepRe  = regexp.MustCompile(`^\s*\{\s*:(\w+)\s*,\s*(?:"([^"]*)"\s*)?(?:,\s*)?(.*?)\}\s*,?\s*$`)
	mixOnlyRe = regexp.MustCompile(`only:\s*(\[[^\]]*\]|:\w+)`)
	// mixWebDeps decide "app"; mixJobDeps decide "worker" when no web dep is there.
	mixWebDeps = []string{"phoenix", "plug_cowboy", "bandit", "cowboy"}
	mixJobDeps = []string{"broadway", "oban", "quantum"}
)

func (mix) parse(_, rel string, body []byte) (Report, error) {
	var r Report
	web, job := false, false
	for i, raw := range strings.Split(string(body), "\n") {
		n := i + 1
		line := raw
		if j := strings.Index(line, "#"); j >= 0 && !strings.Contains(line[:j], `"`) {
			line = line[:j]
		}
		if m := mixAppRe.FindStringSubmatch(line); m != nil && len(r.Publishes) == 0 {
			r.Publishes = append(r.Publishes, Package{Name: Normalize("hex", m[1]), Ecosystem: "hex", File: rel, Line: n, Text: strings.TrimSpace(m[0])})
			continue
		}
		m := mixDepRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		section := "dependencies"
		if o := mixOnlyRe.FindStringSubmatch(m[3]); o != nil && !strings.Contains(o[1], ":prod") {
			section = "dev"
		}
		r.Depends = append(r.Depends, Dependency{
			Name: Normalize("hex", m[1]), Version: m[2], Section: section, Ecosystem: "hex",
			File: rel, Line: n, Text: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ",")),
		})
		if section == "dev" {
			continue
		}
		switch {
		case containsStr(mixWebDeps, m[1]):
			web = true
		case containsStr(mixJobDeps, m[1]):
			job = true
		}
	}
	if len(r.Publishes) == 1 && (web || job) {
		r.Publishes[0].App = true
		if !web {
			r.Publishes[0].Kind = "worker"
		}
	}
	return r, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// rubyAppGems: a Gemfile that names one of these (outside a dev or test
// group) belongs to a program that runs. Web gems make a server, job gems a worker.
var (
	rubyWebGems = []string{"rails", "sinatra", "hanami", "grape", "padrino", "roda", "puma", "unicorn", "falcon", "thin"}
	rubyJobGems = []string{"sidekiq", "resque", "good_job", "que", "shoryuken", "delayed_job"}
)

// gemfileApp returns the package a Gemfile-only application publishes: named
// after its directory (a Gemfile has no name; a root one after the repository), cited at the line of the first
// gem that makes it run. A Gemfile with a gemspec directive belongs to a
// library; a Gemfile of only tooling gems publishes nothing.
func gemfileApp(root, rel string, body []byte, depends []Dependency) (Package, bool) {
	if gemspecRe.Match(body) {
		return Package{}, false
	}
	var hit *Dependency
	kind := "app"
	find := func(gems []string) *Dependency {
		for _, g := range gems { // in the order of the list: the framework first
			for i := range depends {
				if d := &depends[i]; d.Section != "dev" && d.Name == g {
					return d
				}
			}
		}
		return nil
	}
	if hit = find(rubyWebGems); hit == nil {
		hit, kind = find(rubyJobGems), "worker"
	}
	if hit == nil {
		return Package{}, false
	}
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	name := base(dir)
	if dir == "." {
		// A root Gemfile names nothing, and the checkout folder differs per
		// clone: the repository's name is filled in by the scan (Options.RepoName).
		name = rootGemfileName
	}
	if name == "" || name == "." || name == "/" {
		return Package{}, false // a Gemfile names nothing; without a directory name there is no service name
	}
	return Package{
		Name: gemName(name), Ecosystem: "gem", File: rel, Line: hit.Line, Text: hit.Text,
		App: true, Kind: kindIf(kind), Unit: false,
	}, true
}

func gemName(name string) string {
	if name == rootGemfileName {
		return name
	}
	return Normalize("gem", name)
}

func kindIf(k string) string {
	if k == "worker" {
		return "worker"
	}
	return ""
}

var gemspecRe = regexp.MustCompile(`(?m)^\s*gemspec\b`)
