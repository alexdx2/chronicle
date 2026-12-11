package graph

import (
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
	"github.com/alexdx2/chronicle-core/internal/lexis"
)

// The path evaluator's last steps (spec W10 D3): a part that is an environment read takes the values of the
// environment files and the literal fallback; a part that is a parameter takes the argument of every call of
// the function that is resolved. The same steps read site paths, mount prefixes and prefix keys.

const maxParamDepth = 4

// settle replaces the environment reads and the parameters of a value. ok is false, with the part named, when a
// part stays open: the path stops there.
func (c *routeComposer) settle(file string, line int, v Value, depth int) (Value, string, bool) {
	var out Value
	out.Sites = v.Sites
	for _, p := range v.Parts {
		switch p.Kind {
		case PartEnv, PartKey:
			if p.Kind == PartKey && p.Default == "" {
				out.Parts = append(out.Parts, p)
				continue
			}
			vals := map[string]bool{}
			for _, x := range c.res.Cfg.EnvValuesOf(file, p.Text) {
				vals[x] = true
			}
			if c.withDeploy && c.res.Cfg != nil && c.res.Cfg.RouteModel != nil {
				// a unit-wide prefix is a deployment setting as much as a code one: what the deploy documents give the unit counts (W13b part 3)
				for _, x := range c.res.Cfg.DeployEnvValuesOf(c.res.Cfg.RouteModel.UnitOf(file), c.res.Cfg.RouteModel.UnitDirs, p.Text) {
					vals[x] = true
				}
			}
			if p.Default != "" {
				vals[p.Default] = true
			}
			if len(vals) == 0 {
				return v, "the environment variable " + p.Text + " has no value in the repository", false
			}
			if len(vals) > 1 {
				if c.row != nil {
					c.row(file, line, CodePrefixEnvAmbig, p.Text+" has several different values; no prefix applied")
				}
				return v, "the environment variable " + p.Text + " has several values", false
			}
			for x := range vals {
				out.Parts = append(out.Parts, Part{Kind: PartLit, Text: x})
			}
		case PartParam:
			sub, why, ok := c.substParam(file, line, p, depth)
			if !ok {
				return v, why, false
			}
			out.Parts = append(out.Parts, sub.Parts...)
			out.Sites = append(out.Sites, sub.Sites...)
		default:
			out.Parts = append(out.Parts, p)
		}
	}
	return out, "", true
}

// substParam gives a parameter the argument every resolved call of its function passes; callers that disagree leave it open.
func (c *routeComposer) substParam(file string, line int, p Part, depth int) (Value, string, bool) {
	if depth >= maxParamDepth || c.res == nil || c.res.Load == nil || c.res.Index == nil {
		return Value{}, "the parameter " + p.Text + " is not followed further", false
	}
	cf := c.res.Load(file)
	if cf == nil {
		return Value{}, "the parameter " + p.Text, false
	}
	best, bestLine := -1, -1
	for _, s := range cf.Scopes {
		if s.Kind == lexis.ScopeFunc && s.Name != "" && s.Line <= line && line <= maxIntG(s.EndLine, s.Line) && s.Line > bestLine {
			best, bestLine = s.ID, s.Line
		}
	}
	if best < 0 {
		return Value{}, "the parameter " + p.Text + " is no parameter of a function", false
	}
	fn, params := cf.Scopes[best].Name, cf.Scopes[best].Params
	pos := -1
	for i, q := range params {
		if lexicon.Default().BareName(cf.Family, q) == lexicon.Default().BareName(cf.Family, p.Text) {
			pos = i
		}
	}
	if pos < 0 {
		return Value{}, "the parameter " + p.Text + " is no parameter of " + fn, false
	}
	class := ""
	for _, f := range c.res.Index.FuncsNamed(fn) {
		if f.File == file && f.Scope == best {
			class = f.Class
		}
	}
	var got []Value
	seen := map[string]bool{}
	for _, cc := range c.res.Index.Calls[fn] {
		if cc.File == file && cc.Scope == best {
			continue
		}
		if !c.res.Index.CallReaches(cc, file, class, fn) {
			continue // the same name on an unrelated receiver or in a file that does not reach the function
		}
		arg, found := "", false
		idx := 0
		for _, a := range cc.Args {
			if a.Name == p.Text {
				arg, found = a.Text, true
				break
			}
			if a.Name == "" {
				if idx == pos {
					arg, found = a.Text, true
				}
				idx++
			}
		}
		if !found {
			continue
		}
		av := c.res.Resolve(cc.File, strings.TrimSpace(arg), cc.Line)
		if !av.Known() || len(av.Parts) == 0 {
			return Value{}, "the argument of " + fn + " at " + cc.File + " is unknown", false
		}
		sv, why, ok := c.settle(cc.File, cc.Line, av, depth+1)
		if !ok {
			return Value{}, why, false
		}
		for _, q := range sv.Parts {
			if q.Kind != PartLit {
				return Value{}, "the argument of " + fn + " is not a literal", false
			}
		}
		if k := sv.Canonical(); !seen[k] {
			seen[k] = true
			got = append(got, sv)
		}
	}
	if len(got) == 0 {
		return Value{}, "no call of " + fn + " passes the parameter " + p.Text, false
	}
	if len(got) > 1 {
		var ks []string
		for k := range seen {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return Value{}, "the callers of " + fn + " pass different values for " + p.Text + ": " + strings.Join(ks, ", "), false
	}
	return got[0], "", true
}

func maxIntG(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// EnvValuesOf lists the distinct values the dotenv files of the unit of a file give a variable: the files of the nearest
// directory above the file that has one defining it, else the files below the unit's root. Another service's files say
// nothing here.
func (c *ConfigHosts) EnvValuesOf(file, name string) []string {
	if c == nil {
		return nil
	}
	unit := ""
	if c.RouteModel != nil {
		unit = c.RouteModel.UnitOf(file)
	}
	return EnvValuesAt(c.EnvDirs, file, unit, name)
}

// EnvValuesAt climbs from the directory of file to the root and answers with the first directory that defines name; with
// none, the values the files below the unit's root give it (a configuration directory beside the sources).
func EnvValuesAt(dirs map[string]map[string][]string, file, unit, name string) []string {
	dir := path.Dir(file)
	for {
		if dir == "." || dir == "/" {
			dir = ""
		}
		if v := dirs[dir][name]; len(v) > 0 {
			return v
		}
		if dir == "" {
			break
		}
		dir = path.Dir(dir)
	}
	seen := map[string]bool{}
	var out []string
	for d, vars := range dirs {
		if unit != "" && d != unit && !strings.HasPrefix(d, unit+"/") {
			continue
		}
		for _, v := range vars[name] {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	sort.Strings(out)
	return out
}
