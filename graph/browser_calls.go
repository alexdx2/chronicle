package graph

import (
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
	"github.com/alexdx2/chronicle-core/store"
)

// Browser code calls its own origin with a relative URL: fetch('/api/x'),
// request('api/x'), $http.get('api/x'). The address names no host, so the
// ordinary http_call path has nothing to link: a root-relative path is matched
// only to an endpoint somebody already owns, and a path without the leading
// slash reads as a host named after its first segment. The browser resolves
// both against the page, and the page is served by the repository's web entry
// point, so the call is a call to that service when there is exactly one.

var (
	browserCodeExts = map[string]bool{".js": true, ".mjs": true, ".jsx": true, ".ts": true, ".tsx": true, ".vue": true, ".svelte": true, ".html": true, ".htm": true}
	// directories whose files the server hands to the browser as they are
	browserAssetDirs = map[string]bool{"static": true, "public": true, "webapp": true, "wwwroot": true, "www": true, "public_html": true}
	// a client framework or the DOM: the file runs in a page
	// a server renderer: the file builds markup on the server, whatever else it imports
	browserServerRenderRe = regexp.MustCompile(`['"](?:react-dom/server(?:\.\w+)?|react-dom/static|vue/server-renderer|@vue/server-renderer|preact-render-to-string|svelte/server)['"]`)
	browserSourceRe       = regexp.MustCompile(`\bfrom\s*['"](?:react|react-dom(?:/client)?|vue|@angular/core|svelte|preact|solid-js|alpinejs|jquery|lit|lit-element)['"]|\brequire\(\s*['"](?:react|react-dom|vue|jquery)['"]\s*\)|\bdocument\s*\.\s*(?:getElementById|querySelector|createElement|addEventListener)\b|\bwindow\s*\.\s*(?:location|localStorage|addEventListener|document)\b`)
)

// isBrowserCode says whether the file runs in a page: a script, markup or
// component under an asset directory, or one whose source uses a client
// framework or the DOM. src may be empty when the file cannot be read.
func isBrowserCode(file, src string) bool {
	if !browserCodeExts[strings.ToLower(path.Ext(file))] {
		return false
	}
	lower := strings.ToLower(file)
	if strings.Contains(lower, "/node_modules/") || strings.Contains(lower, ".test.") || strings.Contains(lower, ".spec.") ||
		strings.Contains(lower, "/test/") || strings.Contains(lower, "/tests/") || strings.Contains(lower, "/__tests__/") {
		return false
	}
	if src != "" {
		// A comment that mentions the DOM or a framework is not use of it.
		src = string(srccomment.Strip(file, []byte(src)))
		if browserServerRenderRe.MatchString(src) {
			return false
		}
	}
	for _, seg := range strings.Split(path.Dir(lower), "/") {
		if browserAssetDirs[seg] {
			return true
		}
	}
	return src != "" && browserSourceRe.MatchString(src)
}

// browserCodeFile reads the file and says whether it is browser code.
func (g *Graph) browserCodeFile(file string) bool {
	if !browserCodeExts[strings.ToLower(path.Ext(file))] {
		return false
	}
	src, _ := g.readSourceForConfig(file)
	return isBrowserCode(file, src)
}

// serviceOwner is the service whose manifest directory is nearest above the
// file, or nil when no service manifest owns it.
func serviceOwner(services []store.NodeRow, file string) *store.NodeRow {
	var best *store.NodeRow
	bestLen := -1
	for i := range services {
		if services[i].FilePath == "" {
			continue
		}
		dir := path.Dir(services[i].FilePath)
		if dir == "." {
			dir = ""
		}
		if (dir == "" || strings.HasPrefix(file, dir+"/")) && len(dir) > bestLen {
			best, bestLen = &services[i], len(dir)
		}
	}
	return best
}

// webEntryPoint is the service that serves the repository's browser code,
// when exactly one does: the service nearest above (by manifest directory)
// each browser file the snapshot holds, whether this revision read it or an
// earlier one did, so an incremental scan answers as a full scan does. Zero or
// several give nil, and so does a calling file that no service manifest owns.
func (g *Graph) webEntryPoint(domainKey, callerFile string) *store.NodeRow {
	if g.webEntryDomain != domainKey {
		g.webEntryDomain, g.webEntry, g.webEntryServices = domainKey, nil, nil
		services, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Layer: "service", NodeType: "service", Status: "active"})
		if err == nil && len(services) > 0 {
			g.webEntryServices = services
			entries := map[int64]*store.NodeRow{}
			for _, f := range g.snapshotBrowserFiles(domainKey) {
				if o := serviceOwner(services, f); o != nil {
					entries[o.NodeID] = o
				}
			}
			if len(entries) == 1 {
				for _, o := range entries {
					g.webEntry = o
				}
			}
		}
	}
	if g.webEntry == nil || serviceOwner(g.webEntryServices, callerFile) == nil {
		return nil
	}
	return g.webEntry
}

// snapshotBrowserFiles lists the browser files of the domain: the files this
// resolve knows, the files with an active node, and the files with a coverage
// entry.
func (g *Graph) snapshotBrowserFiles(domainKey string) []string {
	seen := map[string]bool{}
	var files []string
	add := func(f string) {
		if f == "" || seen[f] {
			return
		}
		seen[f] = true
		if browserCodeExts[strings.ToLower(path.Ext(f))] && g.browserCodeFile(f) {
			files = append(files, f)
		}
	}
	for _, f := range g.scannedPaths {
		add(f)
	}
	if nodes, err := g.store.ListNodes(store.NodeFilter{Domain: domainKey, Status: "active"}); err == nil {
		for _, n := range nodes {
			add(n.FilePath)
		}
	}
	if rows, err := g.store.ListCoverage(domainKey); err == nil {
		for _, r := range rows {
			add(r.FilePath)
		}
	}
	return files
}

// relativeBrowserURL: a call target written without a leading slash from
// browser code ("api/customer/owners") is a path relative to the page, not a
// host. Templates, symbols, schemes and parent-relative references are left
// to the ordinary reading.
func (g *Graph) relativeBrowserURL(filePath, raw string) (string, bool) {
	t := cleanCallTarget(raw)
	t = strings.TrimPrefix(t, "./")
	if t == "" || strings.HasPrefix(t, "/") || strings.HasPrefix(t, ".") || strings.HasPrefix(t, "$") ||
		strings.Contains(t, "://") || !strings.Contains(t, "/") {
		return "", false
	}
	first := t[:strings.Index(t, "/")]
	if first == "" || strings.ContainsAny(first, ".:{}[]()@$%") || first != strings.ToLower(first) {
		return "", false
	}
	if !g.browserCodeFile(filePath) {
		return "", false
	}
	return "/" + t, true
}
