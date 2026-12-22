package graph

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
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
	"ws": true, "socket.io": true, "socket.io-client": true, "@microsoft/signalr": true, "@aspnet/signalr": true,
	"eventemitter2": true, "@nestjs/websockets": true,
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
	return judgeFactChannel(Fact{Transport: factTransport}, "channel.ts", imports, ruleChannel).Class
}

// channelVerdict is the ruling on one produces/consumes fact in its file: the class, the transport a broker
// proof names, and LocalPush, the ledger detail when the fact is a push that fans out to clients (a local
// transport word on the fact, a SignalR push) and so makes no topic at all.
type channelVerdict struct {
	Class     ChannelClass
	Transport string
	LocalPush string
}

// classifyFactChannel is judgeFactChannel without the push detail.
func classifyFactChannel(f Fact, file string, imports []string, ruleChannel bool) (ChannelClass, string) {
	v := judgeFactChannel(f, file, imports, ruleChannel)
	return v.Class, v.Transport
}

// judgeFactChannel is THE rule of a channel's class (round 3f, item 66), one per file and fact, no per-call
// parsing. In this order:
//
//  1. the fact's own transport decides: a broker transport (manifestkind.BrokerTransport) is a broker and its
//     normalized spelling is the edge's label; a local word (manifestkind.LocalTransport, matched as tokens:
//     signalr, "Azure SignalR Service", websocket, socket.io, in-process, event-emitter) is a local push;
//  2. a file that imports a messaging client (or a rule channel) is a broker, labelled by the import; a
//     publish on a file that imports a cache client that also does pub/sub (redis) is that broker; the C#
//     ProduceAsync the parser read is Confluent.Kafka;
//  3. in a C#-family file (.cs, .razor, .cshtml; lexicon channels.csharp_exts): a fact with the method SendAsync, or any produces fact in a file that imports
//     SignalR, is a local push;
//  4. in the JS/TS family a file that imports an emitter or socket package (events, ws, socket.io,
//     @microsoft/signalr) is local;
//  5. otherwise unknown.
//
// Deliberate limits (CLAUDE.md): a hub push in a file that also imports a messaging client is kept as a topic;
// a SignalR using that exists only as a project-level global using is not seen.
func judgeFactChannel(f Fact, file string, imports []string, ruleChannel bool) channelVerdict {
	tr := strings.TrimSpace(f.Transport)
	switch {
	case tr == "":
	case manifestkind.BrokerTransport(tr):
		// The label: the fact's own specific transport when the file imports a client of that transport; else the
		// first transport an import proves; else the fact's own specific transport (the generic "broker" and
		// "queue" name none).
		own := manifestkind.BrokerTransportLabel(tr)
		label := own
		proven := importProvenTransports(imports)
		if len(proven) > 0 && !(own != "" && slices.Contains(proven, own)) {
			label = proven[0]
		}
		return channelVerdict{Class: ChannelBroker, Transport: label}
	case manifestkind.LocalTransport(tr):
		return channelVerdict{Class: ChannelLocal, LocalPush: "transport " + tr}
	}
	js := isJSFamily(file)
	if t, ok := importedMessagingClient(imports); ok {
		return channelVerdict{Class: ChannelBroker, Transport: t}
	}
	if ruleChannel {
		return channelVerdict{Class: ChannelBroker}
	}
	if strings.EqualFold(f.Method, "publish") {
		for _, spec := range imports {
			if t, ok := manifestkind.PublishClient(spec); ok {
				return channelVerdict{Class: ChannelBroker, Transport: t}
			}
		}
	}
	// The C# parser emits this method for the Confluent.Kafka call; a model that corroborates the fact
	// (ast+llm) states the same call.
	if !js && hasASTOrigin(f.Origin) && strings.EqualFold(f.Method, "ProduceAsync") {
		return channelVerdict{Class: ChannelBroker, Transport: "kafka"}
	}
	if isCSharpFile(file) && (strings.EqualFold(f.Method, "SendAsync") || f.Kind == "produces" && importsSignalR(imports)) {
		return channelVerdict{Class: ChannelLocal, LocalPush: "SignalR push"}
	}
	if js {
		for _, spec := range imports {
			if localChannelPackage(spec) {
				return channelVerdict{Class: ChannelLocal}
			}
		}
	}
	return channelVerdict{Class: ChannelUnknown}
}

func importedMessagingClient(imports []string) (string, bool) {
	for _, spec := range imports {
		if t, ok := manifestkind.MessagingClient(spec); ok {
			return t, true
		}
	}
	return "", false
}

// importProvenTransports are the specific transports the messaging imports of a file name, in import order and
// without repeats; "broker" and the generic "queue" (bull, celery) name no transport and are left out.
func importProvenTransports(imports []string) []string {
	var out []string
	for _, spec := range imports {
		if t, ok := manifestkind.MessagingClient(spec); ok && t != "broker" && t != "queue" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func importsSignalR(imports []string) bool {
	for _, spec := range imports {
		if manifestkind.SignalRImport(spec) {
			return true
		}
	}
	return false
}

// isCSharpFile says the path is of the C# family of the push rule: .cs and the Razor files (lexicon channels).
func isCSharpFile(path string) bool { return lexicon.Default().InCSharpFamily(path) }

// hasASTOrigin: the parser stated the fact, alone ("ast") or with the model beside it ("ast+llm").
func hasASTOrigin(origin string) bool {
	for _, part := range strings.Split(origin, "+") {
		if part == OriginAST {
			return true
		}
	}
	return false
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
	class, transport := classifyFactChannel(fact, g.currentFilePath, g.channelFileImports(), fact.Origin == configUseOrigin)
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

// judgedProducer says a produces fact is the parser's alone, so the producer
// gate judges it: a fact the parser stated with no model beside it (origin
// "ast" in JS/TS, including readings saved before producer_candidate) or a
// fresh structural candidate (no origin yet). A fact the model also stated
// ("ast+llm") and a pure model fact are claims of the model and stay as they were.
func judgedProducer(file string, f Fact) bool {
	return f.Origin == OriginAST && isJSFamily(file) || f.ProducerCandidate && f.Origin == ""
}

// parserOnlyProducer says the parser alone stated the produces fact: origin "ast" (no model beside it), or a
// fact with no origin in a deterministic (structural) resolve or flagged a producer candidate. A pure model fact
// has no origin in a model resolve, and "ast+llm" is a claim of the model too.
func (g *Graph) parserOnlyProducer(f Fact) bool {
	if f.Origin == OriginAST {
		return true
	}
	return f.Origin == "" && (g.detOn() || f.ProducerCandidate)
}

// producerGate judges a parser-only producer fact against the file that states
// it. A fact is dropped when the file proves no channel or the channel is
// local (an in-process emitter
// or a socket: the consumer side is skipped, so a half-recorded event would
// show as outbound traffic).
func (g *Graph) producerGate(filePath string, f Fact) (class ChannelClass, code, detail string) {
	v := judgeFactChannel(f, filePath, g.channelFileImports(), false)
	switch v.Class {
	case ChannelUnknown:
		return v.Class, CodeProducerUnknownChannel, "the file does not establish a messaging or local emitter channel"
	case ChannelLocal:
		if v.LocalPush != "" {
			return v.Class, CodeProducesLocalSkipped, v.LocalPush
		}
		return v.Class, CodeProducesLocalSkipped, "the producer call's channel is an in-process emitter or a socket"
	}
	return v.Class, "", ""
}
