package graph

import (
	"fmt"
	"strings"
)

// DeclaredCall is one method of a declarative HTTP client: an OpenFeign
// interface, a Spring @HttpExchange interface, a Retrofit interface, a Refit
// interface. The route annotation is the call; the scan reads it from the
// source (scan/decl_clients.go) and the resolver turns it into an http_call
// fact at the annotation line (injectDeclaredCalls).
type DeclaredCall struct {
	File   string
	Line   int    // 1-based line of the route annotation
	Class  string // the interface, the caller
	Style  string // feign, http_exchange, retrofit, refit
	Method string // GET, POST, ...
	Path   string // class-level prefix + method path, as written
	// Base is the address the annotation names: `${claims.url}`, a literal
	// URL, or a discovery name (OpenFeign name=). Empty when a registration
	// elsewhere binds the client (a ClientBinding of Class).
	Base string
	Text string // the annotation text on Line, the evidence anchor
}

// AddDeclaredCall records one declarative client method.
func (c *ConfigHosts) AddDeclaredCall(d DeclaredCall) {
	if d.File == "" || d.Line <= 0 || d.Class == "" || d.Method == "" || d.Text == "" {
		return
	}
	c.DeclaredCalls = append(c.DeclaredCalls, d)
}

// joinCallBase puts a base address and a route path together without doubling
// the slash.
func joinCallBase(base, p string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	p = strings.TrimSpace(p)
	if p == "" {
		return base
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return base + p
}

// injectDeclaredCalls turns the methods of declarative clients into http_call
// facts of the file that declares them. The target keeps the path as the file
// writes it (class prefix + method path); the base is the annotation's address
// (resolved through the config table like any other symbolic base), a
// discovery name, or, when the interface names none, nothing: a client
// registration binds it (ConfigHosts.ClientBase by the interface name).
func (g *Graph) injectDeclaredCalls(files []fileFacts, idx map[string]int, seen map[string]bool, domainKey string) []fileFacts {
	c := g.domainConfig
	if c == nil || len(c.DeclaredCalls) == 0 {
		return files
	}
	var scanned map[string]bool
	for _, d := range c.DeclaredCalls {
		if isNonCallSiteFile(d.File) {
			continue
		}
		i, ok := idx[d.File]
		if !ok {
			if scanned == nil {
				scanned = map[string]bool{}
				rows, _ := g.store.ListCoverage(domainKey)
				for _, r := range rows {
					if r.Status == "no_runtime_architecture" || r.Status == "extracted" {
						scanned[r.FilePath] = true
					}
				}
			}
			if !scanned[d.File] {
				continue
			}
			files = append(files, fileFacts{filePath: d.File})
			i = len(files) - 1
			idx[d.File] = i
		}
		key := fmt.Sprintf("%s\x00decl\x00%d\x00%s", d.File, d.Line, d.Method)
		if seen[key] {
			continue
		}
		seen[key] = true
		target := d.Path
		if d.Base != "" {
			target = joinCallBase(d.Base, d.Path)
		} else if !strings.HasPrefix(target, "/") {
			target = "/" + target // Retrofit writes "booking/x": a route, not a host
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", From: d.Class, FromType: "provider", Method: d.Method, Target: target,
			Origin: configUseOrigin, Line: d.Line, EvidenceText: d.Text, Confidence: 1.0,
			Note: d.Style + " client method",
		})
	}
	return files
}
