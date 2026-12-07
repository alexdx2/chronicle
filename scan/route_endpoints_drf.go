package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// Django REST framework routers. `router.register("customers", CustomerViewSet)`
// is the one line that holds the routes of a viewset: list and create on the
// collection, retrieve / update / partial_update / destroy on the detail, one
// route per @action, and, for a DefaultRouter, the API root. Which of them
// exist follows from the viewset's base classes (ModelViewSet, mixins) and
// the methods it defines. A model that reads the viewset sees none of the
// paths and, at best, an @action under a bare path.
//
// The endpoints sit on the register line of the file that builds the router
// (the file's own prefix, from `path("api/", include("app.urls"))`, still
// applies through the Django mount); an @action's own line is a second site and
// the model's guess at it is dropped.

type drfAction struct {
	file    string
	name    string
	detail  bool
	methods []string
	urlPath string
	site    graph.PrefixSite
	lineTop int
	lineEnd int
}

type drfView struct {
	name     string
	file     string
	bases    []string
	defs     map[string]bool
	lookup   string
	actions  []drfAction
	declLine int
}

type drfReg struct {
	file   string
	router string
	prefix string
	view   string
	site   graph.PrefixSite
}

type drfRouter struct {
	file       string
	kind       string // DefaultRouter, SimpleRouter
	rootView   bool
	site       graph.PrefixSite
	includeURL string // prefix of path("x", include(router.urls)) in the same file
}

type drfState struct {
	views   map[string][]*drfView
	regs    []drfReg
	routers map[string]map[string]*drfRouter // file -> var -> router
	roots   map[*drfRouter]bool              // routers whose API root was added
}

var (
	drfClassRe    = regexp.MustCompile(`(?m)^class\s+(\w+)\s*\(([^)]*)\)\s*:`)
	drfRegisterRe = regexp.MustCompile(`(\w+)\s*\.\s*register\s*\(\s*r?(['"])([^'"]*)['"]\s*,\s*([\w.]+)`)
	drfRouterRe   = regexp.MustCompile(`(?m)^[ \t]*(\w+)\s*=\s*(?:\w+\s*\.\s*)?(DefaultRouter|SimpleRouter)\s*\(([^)]*)\)`)
	drfDefRe      = regexp.MustCompile(`(?m)^[ \t]+(?:async\s+)?def\s+(\w+)\s*\(`)
	drfActionRe   = regexp.MustCompile(`(?m)^([ \t]+)@action\s*\(`)
	drfLookupRe   = regexp.MustCompile(`(?m)^[ \t]+lookup_(?:url_kwarg|field)\s*=\s*['"](\w+)['"]`)
	drfIncludeRe  = regexp.MustCompile(`path\s*\(\s*(?:r?)(['"])([^'"]*)['"]\s*,\s*include\s*\(\s*(\w+)\s*\.\s*urls\s*\)`)
)

// scanDRFSource reads viewsets, routers and registrations of one Python file.
func (c *routeCtx) scanDRFSource(f routeScanFile) {
	hasView := strings.Contains(f.src, "ViewSet") || strings.Contains(f.src, "viewsets")
	hasReg := strings.Contains(f.src, ".register(")
	if !hasView && !hasReg {
		return
	}
	st := &c.drf
	if st.views == nil {
		st.views, st.routers = map[string][]*drfView{}, map[string]map[string]*drfRouter{}
	}
	if hasView {
		c.scanDRFViews(f)
	}
	if !hasReg {
		return
	}
	for _, m := range drfRouterRe.FindAllStringSubmatchIndex(f.src, -1) {
		r := &drfRouter{file: f.path, kind: f.src[m[4]:m[5]], site: siteAt(f, m[0])}
		args := f.src[m[6]:m[7]]
		r.rootView = r.kind == "DefaultRouter" && !strings.Contains(strings.ReplaceAll(args, " ", ""), "include_root_view=False")
		if st.routers[f.path] == nil {
			st.routers[f.path] = map[string]*drfRouter{}
		}
		st.routers[f.path][f.src[m[2]:m[3]]] = r
	}
	for _, m := range drfIncludeRe.FindAllStringSubmatch(f.src, -1) {
		if r := st.routers[f.path][m[3]]; r != nil {
			r.includeURL = m[2]
		}
	}
	for _, m := range drfRegisterRe.FindAllStringSubmatchIndex(f.src, -1) {
		view := f.src[m[8]:m[9]]
		if i := strings.LastIndexByte(view, '.'); i >= 0 {
			view = view[i+1:]
		}
		st.regs = append(st.regs, drfReg{file: f.path, router: f.src[m[2]:m[3]], prefix: f.src[m[6]:m[7]], view: view, site: siteAt(f, m[0])})
	}
}

// scanDRFViews reads the classes of a file that look like viewsets.
func (c *routeCtx) scanDRFViews(f routeScanFile) {
	idx := drfClassRe.FindAllStringSubmatchIndex(f.src, -1)
	for n, m := range idx {
		end := len(f.src)
		if n+1 < len(idx) {
			end = idx[n+1][0]
		}
		bases := f.src[m[4]:m[5]]
		body := f.src[m[1]:end]
		v := &drfView{name: f.src[m[2]:m[3]], file: f.path, defs: map[string]bool{}, lookup: "pk", declLine: lineOfOffset(f.src, m[0])}
		for _, b := range strings.Split(bases, ",") {
			if b = strings.TrimSpace(b); b != "" {
				if i := strings.LastIndexByte(b, '.'); i >= 0 {
					b = b[i+1:]
				}
				v.bases = append(v.bases, b)
			}
		}
		for _, d := range drfDefRe.FindAllStringSubmatch(body, -1) {
			v.defs[d[1]] = true
		}
		if lm := drfLookupRe.FindStringSubmatch(body); lm != nil {
			v.lookup = lm[1]
		}
		for _, a := range drfActionRe.FindAllStringSubmatchIndex(body, -1) {
			at := m[1] + a[0] + strings.IndexByte(body[a[0]:], '@')
			args := balancedArg(f.src[m[1]+a[1]:])
			act := drfAction{file: f.path, detail: true, methods: []string{"GET"}, site: siteAt(f, at), lineTop: lineOfOffset(f.src, at)}
			if !drfParseAction(&act, args) {
				continue
			}
			rest := f.src[m[1]+a[1]+len(args):]
			dm := drfDefRe.FindStringSubmatchIndex(rest)
			if dm == nil {
				continue
			}
			act.name = rest[dm[2]:dm[3]]
			act.lineEnd = lineOfOffset(f.src, m[1]+a[1]+len(args)+dm[0]+strings.Index(rest[dm[0]:], "def"))
			if act.urlPath == "" {
				act.urlPath = act.name
			}
			v.actions = append(v.actions, act)
		}
		if strings.Contains(bases, "ViewSet") || strings.Contains(bases, "Mixin") || len(v.actions) > 0 || c.drf.views[v.name] != nil {
			c.drf.views[v.name] = append(c.drf.views[v.name], v)
		}
	}
}

var (
	drfDetailRe  = regexp.MustCompile(`detail\s*=\s*(True|False)`)
	drfMethodsRe = regexp.MustCompile(`methods\s*=\s*[\[(]([^\])]*)[\])]`)
	drfURLPathRe = regexp.MustCompile(`url_path\s*=\s*r?['"]([^'"]*)['"]`)
)

// drfParseAction fills an action from the arguments of @action(...). A call
// without a literal detail is left out.
func drfParseAction(a *drfAction, args string) bool {
	d := drfDetailRe.FindStringSubmatch(args)
	if d == nil {
		return false
	}
	a.detail = d[1] == "True"
	if m := drfMethodsRe.FindStringSubmatch(args); m != nil {
		a.methods = nil
		for _, s := range strings.Split(m[1], ",") {
			if s = strings.Trim(strings.TrimSpace(s), `'"`); s != "" {
				a.methods = append(a.methods, strings.ToUpper(s))
			}
		}
	}
	if u := drfURLPathRe.FindStringSubmatch(args); u != nil {
		a.urlPath = u[1]
	}
	return len(a.methods) > 0
}

// drfModes is what a viewset provides, from its bases and its methods.
func (c *routeCtx) drfModes(v *drfView, depth int) (modes map[string]bool, actions []drfAction, lookup string) {
	modes = map[string]bool{}
	lookup = v.lookup
	for _, b := range v.bases {
		switch b {
		case "ModelViewSet":
			for _, m := range []string{"list", "create", "retrieve", "update", "partial_update", "destroy"} {
				modes[m] = true
			}
		case "ReadOnlyModelViewSet":
			modes["list"], modes["retrieve"] = true, true
		case "ListModelMixin":
			modes["list"] = true
		case "CreateModelMixin":
			modes["create"] = true
		case "RetrieveModelMixin":
			modes["retrieve"] = true
		case "UpdateModelMixin":
			modes["update"], modes["partial_update"] = true, true
		case "DestroyModelMixin":
			modes["destroy"] = true
		default:
			if parents := c.drf.views[b]; len(parents) == 1 && depth < 4 {
				pm, pa, pl := c.drfModes(parents[0], depth+1)
				for k := range pm {
					modes[k] = true
				}
				actions = append(actions, pa...)
				if v.lookup == "pk" {
					lookup = pl
				}
			}
		}
	}
	for _, m := range []string{"list", "create", "retrieve", "update", "partial_update", "destroy"} {
		if v.defs[m] {
			modes[m] = true
		}
	}
	return modes, append(actions, v.actions...), lookup
}

// resolveDRF turns the registrations into endpoints and drops.
func (c *routeCtx) resolveDRF() {
	st := &c.drf
	for _, r := range st.regs {
		router := st.routers[r.file][r.router]
		if router == nil {
			c.note("django", r.file, "the router "+r.router+" is not created in the file that registers on it; its viewset routes are not composed")
			continue
		}
		views := st.views[r.view]
		if len(views) != 1 {
			c.note("django", r.file, "the viewset "+r.view+" is not declared exactly once; its routes are not composed")
			continue
		}
		modes, actions, lookup := c.drfModes(views[0], 0)
		base := joinPath(router.includeURL, r.prefix)
		add := func(method, p string, site graph.PrefixSite, extra ...graph.PrefixSite) {
			c.t.AddRouteEndpoint(graph.RouteEndpoint{File: r.file, Line: site.Line, Method: method, Path: p, Text: site.Text,
				Note: "DRF " + router.kind + " register(" + r.prefix + ", " + r.view + ")", Sites: extra, FromType: "controller"})
		}
		if router.rootView && !c.drf.rootDone(router) {
			add("GET", joinPath(router.includeURL, ""), router.site)
		}
		coll, detail := base, joinPath(base, "{"+lookup+"}")
		for _, e := range []struct {
			mode, method, path string
		}{
			{"list", "GET", coll}, {"create", "POST", coll},
			{"retrieve", "GET", detail}, {"update", "PUT", detail}, {"partial_update", "PATCH", detail}, {"destroy", "DELETE", detail},
		} {
			if modes[e.mode] {
				add(e.method, e.path, r.site)
			}
		}
		for _, a := range actions {
			p := joinPath(coll, a.urlPath)
			if a.detail {
				p = joinPath(detail, a.urlPath)
			}
			for _, m := range a.methods {
				add(m, p, r.site, a.site)
			}
			if a.lineTop > 0 {
				c.t.AddRouteDrop(graph.RouteDrop{File: a.file, LineFrom: a.lineTop, LineTo: a.lineEnd,
					Reason: "DRF action " + r.view + "." + a.name + " is composed from the router registration"})
			}
		}
	}
}

// rootDone says the API root of a router was already added (several
// registrations on one router share it).
func (s *drfState) rootDone(r *drfRouter) bool {
	if s.roots == nil {
		s.roots = map[*drfRouter]bool{}
	}
	if s.roots[r] {
		return true
	}
	s.roots[r] = true
	return false
}
