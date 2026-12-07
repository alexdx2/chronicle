package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/graph"
)

// Contract-first Spring controllers. An OpenAPI generator writes an interface
// that carries the mappings (`@RequestMapping(method = RequestMethod.GET, value
// = "/policies/{policyId}")`); the controller implements it and overrides the
// methods, with no mapping of its own. The endpoint is the interface's mapping
// (with the context path of the controller's module); the place the code
// serves it is the controller's override. A model that reads the controller
// sees no path and guesses one.

type ifaceMapping struct {
	verbs []string
	path  string
	site  graph.PrefixSite
}

type mappedIface struct {
	name    string
	file    string
	base    string
	baseAt  graph.PrefixSite
	methods map[string][]ifaceMapping // method name -> mappings; two overloads are ambiguous
	count   map[string]int
}

type ifaceOverride struct {
	name string
	site graph.PrefixSite
}

type ifaceController struct {
	name      string
	file      string
	supers    []string
	overrides []ifaceOverride
	ownRoutes bool // the controller carries a mapping annotation itself
}

type ifaceState struct {
	ifaces      map[string][]*mappedIface
	controllers []*ifaceController
}

var (
	mappingVerbRe  = regexp.MustCompile(`RequestMethod\s*\.\s*(\w+)`)
	mappingValueRe = regexp.MustCompile(`(?:value|path)\s*=\s*(?:\{\s*)?"([^"]*)"`)
	classHeadRe    = regexp.MustCompile(`\b(class|interface)\s+(\w+)`)
	implementsRe   = regexp.MustCompile(`\bimplements\s+([^{]*)|\)\s*:\s*([^{]*)|\b(?:class|interface)\s+\w+\s*:\s*([^{]*)`)
)

var shortMappings = map[string]string{"GetMapping": "GET", "PostMapping": "POST", "PutMapping": "PUT", "DeleteMapping": "DELETE", "PatchMapping": "PATCH"}

// mappingOf reads one mapping annotation: its verbs and path. ok is false for a
// path that is a placeholder or an expression.
func mappingOf(a jaxAnnot) (verbs []string, p string, ok bool) {
	switch {
	case a.name == "RequestMapping":
		for _, m := range mappingVerbRe.FindAllStringSubmatch(a.arg, -1) {
			verbs = append(verbs, strings.ToUpper(m[1]))
		}
	case shortMappings[a.name] != "":
		verbs = []string{shortMappings[a.name]}
	default:
		return nil, "", false
	}
	if m := mappingValueRe.FindStringSubmatch(a.arg); m != nil {
		p = m[1]
	} else if m := jaxStrLit.FindStringSubmatch(a.arg); m != nil && !strings.Contains(a.arg, "=") {
		p = m[1]
	}
	if strings.Contains(p, "${") {
		return nil, "", false
	}
	return verbs, p, true
}

// scanIfaceSource reads the interfaces with mappings and the controllers that
// implement an interface, in one Java or Kotlin file.
func (c *routeCtx) scanIfaceSource(f routeScanFile) {
	if !strings.Contains(f.src, "Mapping") && !strings.Contains(f.src, "Controller") {
		return
	}
	st := &c.iface
	if st.ifaces == nil {
		st.ifaces = map[string][]*mappedIface{}
	}
	for _, m := range splitMembers(f.src, 0, len(f.src)) {
		if m.bodyFrom < 0 {
			continue
		}
		annots, hdr := annotationsOf(f.src, m.hdrFrom, m.hdrTo)
		cm := classHeadRe.FindStringSubmatch(hdr)
		if cm == nil {
			continue
		}
		if cm[1] == "interface" {
			c.scanMappedIface(f, m, annots, cm[2])
		} else {
			c.scanIfaceController(f, m, annots, hdr, cm[2])
		}
	}
}

func (c *routeCtx) scanMappedIface(f routeScanFile, m member, annots []jaxAnnot, name string) {
	mi := &mappedIface{name: name, file: f.path, methods: map[string][]ifaceMapping{}, count: map[string]int{}}
	for _, a := range annots {
		if _, p, ok := mappingOf(a); ok && a.name == "RequestMapping" {
			mi.base, mi.baseAt = p, siteAt(f, a.off)
		}
	}
	any := false
	for _, mm := range splitMembers(f.src, m.bodyFrom, m.bodyTo) {
		mAnnots, hdr := annotationsOf(f.src, mm.hdrFrom, mm.hdrTo)
		mname, _, ok := signatureOf(hdr)
		if !ok {
			continue
		}
		mi.count[mname]++
		for _, a := range mAnnots {
			if verbs, p, ok := mappingOf(a); ok && len(verbs) > 0 {
				mi.methods[mname] = append(mi.methods[mname], ifaceMapping{verbs: verbs, path: p, site: siteAt(f, a.off)})
				any = true
			}
		}
	}
	if any {
		c.iface.ifaces[name] = append(c.iface.ifaces[name], mi)
	}
}

func (c *routeCtx) scanIfaceController(f routeScanFile, m member, annots []jaxAnnot, hdr, name string) {
	isCtl := false
	own := false
	for _, a := range annots {
		switch a.name {
		case "RestController", "Controller":
			isCtl = true
		default:
			if _, _, ok := mappingOf(a); ok {
				own = true
			}
		}
	}
	if !isCtl {
		return
	}
	sm := implementsRe.FindStringSubmatch(hdr)
	if sm == nil {
		return
	}
	ctl := &ifaceController{name: name, file: f.path, ownRoutes: own}
	for _, id := range jaxIdentRe.FindAllString(sm[1]+sm[2]+sm[3], -1) {
		ctl.supers = append(ctl.supers, id)
	}
	for _, mm := range splitMembers(f.src, m.bodyFrom, m.bodyTo) {
		mAnnots, mh := annotationsOf(f.src, mm.hdrFrom, mm.hdrTo)
		overrides := strings.Contains(mh, "override ")
		for _, a := range mAnnots {
			if _, _, ok := mappingOf(a); ok {
				ctl.ownRoutes = true
			}
			if a.name == "Override" {
				overrides = true
			}
		}
		if !overrides {
			continue
		}
		mname, _, ok := signatureOf(mh)
		if !ok {
			continue
		}
		off := mm.hdrFrom + strings.Index(f.src[mm.hdrFrom:mm.hdrTo], mname+"(")
		if off < mm.hdrFrom {
			continue
		}
		ctl.overrides = append(ctl.overrides, ifaceOverride{name: mname, site: siteAt(f, off)})
	}
	c.iface.controllers = append(c.iface.controllers, ctl)
}

// resolveIface composes the endpoints of every controller that overrides a
// mapped interface method.
func (c *routeCtx) resolveIface() {
	for _, ctl := range c.iface.controllers {
		if ctl.ownRoutes {
			continue // a controller with mappings of its own is the model's to read
		}
		composed := 0
		for _, sup := range ctl.supers {
			ifs := c.iface.ifaces[sup]
			if len(ifs) != 1 {
				continue
			}
			mi := ifs[0]
			for _, ov := range ctl.overrides {
				ms := mi.methods[ov.name]
				if len(ms) != 1 || mi.count[ov.name] != 1 {
					continue
				}
				sites := []graph.PrefixSite{ms[0].site}
				if mi.base != "" {
					sites = append(sites, mi.baseAt)
				}
				for _, verb := range ms[0].verbs {
					c.t.AddRouteEndpoint(graph.RouteEndpoint{File: ctl.file, Line: ov.site.Line, Method: verb,
						Path: joinPath(mi.base, ms[0].path), Text: ov.site.Text, Sites: sites,
						Note: "mapping of " + mi.name + " (" + mi.file + "), implemented by " + ctl.name + "." + ov.name})
					composed++
				}
			}
		}
		if composed > 0 {
			// the controller shows no route: what the model wrote for it is a guess
			c.t.AddRouteDrop(graph.RouteDrop{File: ctl.file, All: true, Reason: ctl.name + " serves the mappings of the interface it implements"})
		}
	}
}
