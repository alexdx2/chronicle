package graph

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/manifestkind"
)

// ChannelClass says what a produces/consumes channel is, by evidence in the
// file that states it.
type ChannelClass string

const (
	ChannelBroker  ChannelClass = "broker"  // a transport is proven
	ChannelLocal   ChannelClass = "local"   // an in-process or socket mechanism is proven
	ChannelUnknown ChannelClass = "unknown" // neither is proven
)

// localChannelPackages are the packages whose events never leave the process
// (or the socket): an emitter, a WebSocket.
var localChannelPackages = map[string]bool{
	"events": true, "node:events": true, "eventemitter3": true, "@nestjs/event-emitter": true,
	"ws": true, "socket.io": true, "socket.io-client": true,
}

// ClassifyChannel decides from the fact and the file that states it, never
// from the domain as a whole: a domain without a broker proves nothing about
// a channel, and a domain with one proves nothing either. imports are the
// file's import specifiers (AST facts). First match wins: a transport on the
// fact or a scan-config rule is a broker; an import of a broker client is a
// broker; an import of an emitter or socket library is local; otherwise the
// channel is unknown.
func ClassifyChannel(factTransport string, imports []string, ruleChannel bool) ChannelClass {
	if strings.TrimSpace(factTransport) != "" || ruleChannel {
		return ChannelBroker
	}
	pkgs := make([]string, 0, len(imports))
	for _, spec := range imports {
		if p := importPackage(spec); p != "" {
			pkgs = append(pkgs, p)
		}
	}
	for _, p := range pkgs {
		if t := manifestkind.InfraTypeForName(p); t == "broker" || t == "queue" {
			return ChannelBroker
		}
	}
	for _, p := range pkgs {
		if localChannelPackages[p] {
			return ChannelLocal
		}
	}
	return ChannelUnknown
}

// importPackage reduces an import specifier to its package: "amqplib/callback_api"
// is "amqplib", "@nestjs/microservices/x" is "@nestjs/microservices". A relative
// or absolute path names no package.
func importPackage(spec string) string {
	s := strings.ToLower(strings.TrimSpace(spec))
	if s == "" || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") {
		return ""
	}
	parts := strings.Split(s, "/")
	if strings.HasPrefix(s, "@") {
		if len(parts) < 2 {
			return s
		}
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// strongerChannelClass folds the classes of a topic's edges: broker beats
// unknown beats local, so one proven transport is enough and one unproven
// channel is never hidden by a proven local one.
func strongerChannelClass(a, b ChannelClass) ChannelClass {
	rank := func(c ChannelClass) int {
		switch c {
		case ChannelBroker:
			return 3
		case ChannelUnknown:
			return 2
		case ChannelLocal:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// fileImportSpecifiers lists the import specifiers a file's facts state.
func fileImportSpecifiers(facts []Fact) []string {
	var out []string
	for _, f := range facts {
		if f.Kind == "import" && f.To != "" {
			out = append(out, f.To)
		}
	}
	return out
}

// channelEdgeMetadata is the metadata of a PUBLISHES_TOPIC / CONSUMES_TOPIC
// edge: the class of the channel, decided from the fact and the file being
// resolved (a channel the scan configuration or the config pass injected
// counts as a rule channel). Two facts of one revision that state the same
// edge keep the stronger class; an edge from an earlier revision is judged
// afresh, so a dropped import downgrades it.
func (g *Graph) channelEdgeMetadata(fact Fact, edgeKey string, revisionID int64) string {
	class := ClassifyChannel(fact.Transport, g.channelFileImports(), fact.Origin == configUseOrigin)
	if prev, err := g.store.GetEdgeByKey(edgeKey); err == nil && prev != nil && prev.LastSeenRevisionID == revisionID {
		var m map[string]any
		if json.Unmarshal([]byte(prev.Metadata), &m) == nil {
			if c, _ := m["channel_class"].(string); c != "" {
				class = strongerChannelClass(ChannelClass(c), class)
			}
		}
	}
	return `{"channel_class":"` + string(class) + `"}`
}

var jsImportSpecRe = regexp.MustCompile(`(?m)(?:\bfrom|\bimport|\brequire\s*\()\s*['"]([^'"\n]+)['"]`)

// channelFileImports are the import specifiers of the file being resolved:
// the import facts it carries plus, for a JavaScript or TypeScript file, the
// specifiers its own source states. The parser keeps only relative imports,
// so a package import (kafkajs, ws) is read from the file that states the
// channel, never from another file or the domain.
func (g *Graph) channelFileImports() []string {
	specs := append([]string(nil), g.currentFileImportSpecs...)
	switch strings.ToLower(filepath.Ext(g.currentFilePath)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		if src, ok := g.channelSource(g.currentFilePath); ok {
			for _, m := range jsImportSpecRe.FindAllStringSubmatch(src, -1) {
				specs = append(specs, m[1])
			}
		}
	}
	return specs
}

func (g *Graph) channelSource(path string) (string, bool) {
	if g.channelSourceReader != nil {
		b, err := g.channelSourceReader(path)
		return string(b), err == nil
	}
	return g.readSourceForConfig(path)
}
