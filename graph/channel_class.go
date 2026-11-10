package graph

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/manifestkind"
	"github.com/alexdx2/chronicle-core/truth/scancfg"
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
// file's import specifiers. First match wins: a local transport string is
// local; any other transport on the fact, or a scan-config rule, is a broker;
// an import of a messaging client library is a broker; an import of an
// emitter or socket library is local; otherwise the channel is unknown.
func ClassifyChannel(factTransport string, imports []string, ruleChannel bool) ChannelClass {
	c, _ := classifyChannel(factTransport, imports, ruleChannel)
	return c
}

// classifyChannel also returns the transport a client library proved.
func classifyChannel(factTransport string, imports []string, ruleChannel bool) (ChannelClass, string) {
	if tr := strings.ToLower(strings.TrimSpace(factTransport)); tr != "" {
		if localTransports[tr] {
			return ChannelLocal, ""
		}
		return ChannelBroker, ""
	}
	if ruleChannel {
		return ChannelBroker, ""
	}
	for _, spec := range imports {
		if tr, ok := manifestkind.MessagingClient(spec); ok {
			return ChannelBroker, tr
		}
	}
	for _, spec := range imports {
		if localChannelPackage(spec) {
			return ChannelLocal, ""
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
	class, transport := classifyChannel(fact.Transport, g.channelFileImports(), fact.Origin == configUseOrigin)
	meta := map[string]any{}
	if prev, err := g.store.GetEdgeByKey(edgeKey); err == nil && prev != nil && prev.LastSeenRevisionID == revisionID {
		var m map[string]any
		if json.Unmarshal([]byte(prev.Metadata), &m) == nil {
			if c, _ := m["channel_class"].(string); c != "" {
				if stronger := strongerChannelClass(ChannelClass(c), class); stronger != class {
					class = stronger
					transport, _ = m["transport"].(string)
				}
			}
		}
	}
	meta["channel_class"] = string(class)
	// "broker" names no transport (@nestjs/microservices, MassTransit speak
	// several): it is not recorded, so a label never claims more than was proven.
	if transport != "" && transport != "broker" && strings.TrimSpace(fact.Transport) == "" {
		meta["transport"] = transport
	}
	b, _ := json.Marshal(meta)
	return string(b)
}

var quotedSpecRe = regexp.MustCompile(`["'` + "`" + `]([^"'` + "`" + `\n]+)["'` + "`" + `]`)
var bareSpecRe = regexp.MustCompile(`[A-Za-z0-9_@$][A-Za-z0-9_.@/$\-]*`)

// channelFileImports are the import specifiers of the file being resolved:
// the import facts it carries plus what the file's own source imports, read
// with the repository's language-neutral import matcher (scancfg.ImportStatements:
// line-anchored, comments blanked). The parser keeps only relative imports, so
// a package import (kafkajs, org.apache.kafka, a Go module) comes from the file
// that states the channel, never from another file or the domain.
func (g *Graph) channelFileImports() []string {
	specs := append([]string(nil), g.currentFileImportSpecs...)
	if filepath.Ext(g.currentFilePath) == "" {
		return specs
	}
	src, ok := g.channelSource(g.currentFilePath)
	if !ok {
		return specs
	}
	for _, st := range scancfg.ImportStatements(g.currentFilePath, []byte(src)) {
		if q := quotedSpecRe.FindAllStringSubmatch(st, -1); len(q) > 0 {
			for _, m := range q {
				specs = append(specs, m[1])
			}
			continue
		}
		// Java, Python, C#, Rust: bare dotted names; the statement keywords
		// are not packages.
		for _, tok := range bareSpecRe.FindAllString(st, -1) {
			switch tok {
			case "import", "from", "using", "use", "require", "static", "as", "global":
				continue
			}
			specs = append(specs, strings.TrimRight(tok, "."))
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
