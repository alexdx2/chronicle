package graph

import (
	"encoding/json"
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

// localTransports are the transport strings that name an in-process or
// socket mechanism, not a broker.
var localTransports = map[string]bool{
	"websocket": true, "ws": true, "socket.io": true, "in-process": true, "inprocess": true,
	"local": true, "event-emitter": true, "eventemitter": true,
}

// ClassifyChannel decides from the fact and the file that states it, never
// from the domain as a whole: a domain without a broker proves nothing about
// a channel, and a domain with one proves nothing either. imports are the
// file's module paths. First match wins: a local transport string is local; a
// known broker or queue transport on the fact, or a scan-config rule, is a
// broker; an import of a messaging client library is a broker; an import of an
// emitter or socket library is local; otherwise the channel is unknown. Any
// other transport string proves nothing and the imports decide.
func ClassifyChannel(factTransport string, imports []string, ruleChannel bool) ChannelClass {
	c, _ := classifyChannel(factTransport, imports, ruleChannel, true)
	return c
}

// classifyChannel also returns the transport a client library proved. The
// local-event set applies to the JS/TS family only (jsFamily).
func classifyChannel(factTransport string, imports []string, ruleChannel, jsFamily bool) (ChannelClass, string) {
	tr := strings.ToLower(strings.TrimSpace(factTransport))
	if localTransports[tr] {
		return ChannelLocal, ""
	}
	if manifestkind.BrokerTransport(tr) || ruleChannel {
		return ChannelBroker, ""
	}
	for _, spec := range imports {
		if t, ok := manifestkind.MessagingClient(spec); ok {
			return ChannelBroker, t
		}
	}
	if jsFamily {
		for _, spec := range imports {
			if localChannelPackage(spec) {
				return ChannelLocal, ""
			}
		}
	}
	return ChannelUnknown, ""
}

// localChannelPackage: the specifier is a local-set package, whole or as a
// sub-path ("socket.io/client"); a relative path never is.
func localChannelPackage(spec string) bool {
	s := strings.ToLower(strings.TrimSpace(spec))
	if s == "" || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") {
		return false
	}
	if localChannelPackages[s] {
		return true
	}
	parts := strings.Split(s, "/")
	if strings.HasPrefix(s, "@") && len(parts) >= 2 {
		return localChannelPackages[parts[0]+"/"+parts[1]]
	}
	return localChannelPackages[parts[0]]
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
// counts as a rule channel), plus the transport a client library proved when
// the fact named none. Two facts of one revision that state the same edge keep
// the stronger class; an edge from an earlier revision is judged afresh, so a
// dropped import downgrades it.
func (g *Graph) channelEdgeMetadata(fact Fact, edgeKey string, revisionID int64) string {
	class, transport := classifyChannel(fact.Transport, g.channelFileImports(), fact.Origin == configUseOrigin, isJSFamily(g.currentFilePath))
	if prev, err := g.store.GetEdgeByKey(edgeKey); err == nil && prev != nil && prev.LastSeenRevisionID == revisionID {
		var m map[string]any
		if json.Unmarshal([]byte(prev.Metadata), &m) == nil {
			pc, _ := m["channel_class"].(string)
			pt, _ := m["transport"].(string)
			switch stronger := strongerChannelClass(ChannelClass(pc), class); {
			case pc != "" && stronger != class:
				class, transport = stronger, pt
			case pc != "" && stronger == class && transport == "":
				transport = pt // a later fact without a proven transport does not erase it
			}
		}
	}
	meta := map[string]any{"channel_class": string(class)}
	// "broker" names no transport (@nestjs/microservices, MassTransit speak
	// several): it is not recorded, so a label never claims more than was proven.
	if transport != "" && transport != "broker" {
		meta["transport"] = transport
	}
	b, _ := json.Marshal(meta)
	return string(b)
}

// channelFileImports are the module paths of the file being resolved: the
// import facts it carries plus what the file's own source imports (moduleImports:
// per language family, comments and strings masked). The parser keeps only
// relative imports, so a package import (kafkajs, org.apache.kafka, a Go
// module) comes from the file that states the channel, never from another file
// or the domain.
func (g *Graph) channelFileImports() []string {
	specs := append([]string(nil), g.currentFileImportSpecs...)
	if src, ok := g.channelSource(g.currentFilePath); ok {
		specs = append(specs, moduleImports(g.currentFilePath, []byte(src))...)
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
