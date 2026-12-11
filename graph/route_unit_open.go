package graph

import "strings"

// Unit-wide prefixes that are configured by an expression (W13b part 3). The scan keeps such a prefix as the
// expression it read (RoutePrefix.Expr); the composer settles it with the repository's value resolver the way it
// settles a mount or scope prefix: a code expression through the resolver and the environment values, a property
// text (`${KEY:default}`, `${other.key}`) through the properties the module's configuration names and the
// environment values. A prefix nothing settles is unknown, not empty.

// unitPrefixes is the table of unit prefixes with every expression settled that can be; one that cannot stays an
// expression (Expr set, Prefix empty). Built once per composer.
func (c *routeComposer) unitPrefixes(cfg *ConfigHosts) []RoutePrefix {
	if cfg == nil {
		return nil
	}
	open := false
	for _, rp := range cfg.RoutePrefixes {
		if rp.Expr != "" {
			open = true
			break
		}
	}
	if !open || c == nil || c.res == nil {
		return cfg.RoutePrefixes
	}
	if c.unitFor == cfg && len(c.unitTable) == len(cfg.RoutePrefixes) {
		return c.unitTable
	}
	out := append([]RoutePrefix(nil), cfg.RoutePrefixes...)
	c.withDeploy = true
	defer func() { c.withDeploy = false }()
	for i := range out {
		if out[i].Expr == "" {
			continue
		}
		text, sites, ok := c.settleUnitExpr(out[i])
		if !ok {
			continue
		}
		out[i].Prefix = NormalizePrefix(text)
		out[i].Expr = ""
		out[i].Sites = append(append([]PrefixSite{}, out[i].Sites...), sites...)
	}
	c.unitFor, c.unitTable = cfg, out
	return out
}

// settleUnitExpr reads the expression of a unit prefix as a path.
func (c *routeComposer) settleUnitExpr(rp RoutePrefix) (string, []PrefixSite, bool) {
	site := PrefixSite{}
	if len(rp.Sites) > 0 {
		site = rp.Sites[0]
	}
	if strings.Contains(rp.Expr, "${") {
		text, sites, ok := c.settleProp(rp.Expr, site.File, site.Line, rp.Refs, 0)
		if !ok || badPrefixValue(text) != "" {
			return "", nil, false
		}
		return text, sites, true
	}
	segs, sites, ok := c.resolve(&RoutePath{Text: rp.Expr, File: site.File, Line: site.Line, Expr: true}, PrefixSite{})
	if !ok {
		return "", nil, false
	}
	for _, seg := range segs {
		if strings.Trim(seg, "0123456789") == "" {
			return "", nil, false // a number (a port) is no path segment of a prefix
		}
	}
	return "/" + strings.Join(segs, "/"), sites, true
}

const maxPropDepth = 4

// settleProp reads a property text: its literal parts stay, a `${key}` is the property of the module's
// configuration that carries the key (itself read the same way), else an environment read with the default the
// placeholder names (settle: the values the repository's environment files and deployment documents give it).
func (c *routeComposer) settleProp(text, file string, line int, refs []RouteProp, depth int) (string, []PrefixSite, bool) {
	var v Value
	var sites []PrefixSite
	rest := text
	for {
		i := strings.Index(rest, "${")
		if i < 0 {
			if rest != "" {
				v.Parts = append(v.Parts, Part{Kind: PartLit, Text: rest})
			}
			break
		}
		j := strings.Index(rest[i:], "}")
		if j < 0 {
			return "", nil, false
		}
		if i > 0 {
			v.Parts = append(v.Parts, Part{Kind: PartLit, Text: rest[:i]})
		}
		key, def, _ := strings.Cut(rest[i+2:i+j], ":")
		key = strings.TrimSpace(key)
		if ref, found := findRouteProp(refs, key); found && depth < maxPropDepth {
			sub, ss, ok := c.settleProp(ref.Value, ref.Site.File, ref.Site.Line, refs, depth+1)
			if !ok {
				return "", nil, false
			}
			v.Parts = append(v.Parts, Part{Kind: PartLit, Text: sub})
			sites = append(sites, ref.Site)
			sites = append(sites, ss...)
		} else {
			v.Parts = append(v.Parts, Part{Kind: PartEnv, Text: key, Default: def})
		}
		rest = rest[i+j+1:]
	}
	sv, _, ok := c.settle(file, line, v, 0)
	if !ok {
		return "", nil, false
	}
	var b strings.Builder
	for _, p := range sv.Parts {
		if p.Kind != PartLit {
			return "", nil, false
		}
		b.WriteString(p.Text)
	}
	return b.String(), append(sites, sv.Sites...), true
}

func findRouteProp(refs []RouteProp, key string) (RouteProp, bool) {
	for _, r := range refs {
		if r.Key == key {
			return r, true
		}
	}
	return RouteProp{}, false
}
