package verify

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// ChannelNameContext identifies model assertions graded against broker syntax.
const ChannelNameContext = "channel_name"

// channelComputedWindow is how far a citation may sit from a call with a
// computed name and still make the claim inconclusive (a displaced citation).
const channelComputedWindow = 25

var channelExpression = regexp.MustCompile(`^[a-zA-Z_$][\w$.]*$`)
var channelSender = regexp.MustCompile(`(?i)(broker|producer|publisher|kafka|queue|amqp|bus|nats|redis|mqtt|centrifug)`)
var channelSocket = regexp.MustCompile(`(?i)(socket|websocket|^ws$|\.ws$)`)

// Callee names that carry no channel: logging, HTTP and adapter calls.
var channelOtherCall = regexp.MustCompile(`(?i)^(log|debug|info|warn|warning|error|trace|print|println|printf|fatal|infof|errorf|logf|sprintf|get|post|put|patch|delete|head|options)$|adapter|http|request|fetch|axios`)

// Object keys whose value tells kinds of messages apart.
var channelDiscriminator = map[string]bool{
	"type": true, "kind": true, "event": true, "eventtype": true, "action": true, "status": true, "level": true,
}

// IsChannelConfigFile recognizes configuration files whose evidence uses the
// existing text verifier.
func IsChannelConfigFile(file string) bool {
	base := strings.ToLower(path.Base(file))
	switch path.Ext(base) {
	case ".json", ".yaml", ".yml", ".properties", ".toml", ".ini", ".conf", ".config", ".cfg", ".env", ".tf":
		return true
	}
	return strings.HasPrefix(base, ".env.")
}

// Methods whose literal argument can name a channel. Spring and NestJS names
// that are annotations only count after an `@`.
var channelMethods = map[string]bool{
	"publish": true, "subscribe": true, "psubscribe": true, "produce": true, "produceasync": true, "consume": true,
	"convertandsend": true, "send": true, "sendtoqueue": true, "assertqueue": true, "assertexchange": true,
	"bindqueue": true, "topic": true, "channel": true, "newsubscription": true, "kafkalistener": true,
	"rabbitlistener": true, "jmslistener": true, "call": true, "do": true, "sendcommand": true,
	"sendbatch": true, "basic_publish": true, "basic_consume": true, "basic_get": true, "queue_declare": true,
	"exchange_declare": true, "queue_bind": true, "send_and_wait": true, "send_task": true, "xadd": true,
	"queuesubscribe": true, "producerrecord": true, "send_message": true, "sendmessage": true,
	"send_message_batch": true, "sendmessagebatch": true, "publish_message": true, "publishmessage": true,
	"put_record": true, "putrecord": true, "put_events": true, "putevents": true,
}

// Object keys under which a literal is data of a message, not the name of a
// channel. A literal under any other key of a broker call is a shape the
// check does not know (TopicArn, QueueUrl, routing_key ...).
var channelNonNameKeys = map[string]bool{
	"value": true, "values": true, "messages": true, "key": true, "keys": true, "groupid": true, "group_id": true,
	"data": true, "payload": true, "body": true, "messagebody": true, "message": true, "headers": true,
	"partition": true, "partitionkey": true, "timestamp": true, "content": true, "text": true, "id": true,
	"containerfactory": true, "clientid": true, "client_id": true, "acks": true, "compression": true,
	"timeout": true, "retry": true, "retries": true, "durable": true,
}

var channelClientReceiver = regexp.MustCompile(`(?i)client|proxy`)
var channelHTTPReceiver = regexp.MustCompile(`(?i)^(got|axios|superagent|request|needle)$|http|fetch|adapter|api`)
var channelURIScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

var channelAnnotations = map[string]bool{
	"queue": true, "exchange": true, "eventpattern": true, "messagepattern": true, "queuebinding": true,
}

// Go composite literals that carry a Topic field.
var channelComposites = map[string]bool{
	"producermessage": true, "message": true, "readerconfig": true, "writerconfig": true, "consumerconfig": true,
}

// A call the check recognizes: the index of its opening delimiter, and the
// receiver and lower-case method of its callee.
type channelCall struct {
	open             int
	receiver, method string
}

func channelCallAt(tokens []sourceToken, i int, localPublish bool) (channelCall, bool) {
	open := i + 1
	if open < len(tokens) && tokens[open].text == "<" {
		for end := open + 1; end < len(tokens) && end < open+8; end++ {
			if tokens[end].text == ">" {
				open = end + 1
				break
			}
		}
	}
	if open >= len(tokens) {
		return channelCall{}, false
	}
	receiver, method := "", strings.ToLower(tokens[i].text)
	if last := strings.LastIndexByte(method, '.'); last >= 0 {
		receiver, method = method[:last], method[last+1:]
	}
	annotation := i > 0 && tokens[i-1].text == "@"
	switch tokens[open].text {
	case "{":
		if !channelComposites[method] || i > 0 && channelDeclaration(tokens[i-1].text) {
			return channelCall{}, false
		}
	case "(":
		switch {
		case channelAnnotations[method]:
			if !annotation {
				return channelCall{}, false
			}
		case channelMethods[method]:
			if method == "publish" && receiver == "" && localPublish {
				return channelCall{}, false
			}
		default:
			return channelCall{}, false
		}
	default:
		return channelCall{}, false
	}
	return channelCall{open: open, receiver: receiver, method: method}, true
}

func channelDeclaration(word string) bool {
	switch word {
	case "interface", "class", "type", "enum", "struct", "record":
		return true
	}
	return false
}

// checkChannelName grades a model channel against one file. Supported: a
// broker call or declaration takes the name. Unsupported only on positive
// evidence: the name is absent as a literal, or every occurrence stands in a
// position that cannot name a channel. Anything else is inconclusive.
func checkChannelName(content []byte, file, claim string, cited int) *Result {
	incomplete := len(content) >= EndpointPathReadLimit
	if incomplete {
		content = content[:EndpointPathReadLimit]
	}
	tokens := tokenizeSource(srccomment.Strip(file, content))
	constants, bindings := channelConstants(tokens)
	localPublish := hasLocalEmitterPublish(tokens)
	ext := strings.ToLower(path.Ext(file))
	scan := &channelScan{tokens: tokens, bindings: bindings, localPublish: localPublish, file: file,
		phoenix: ext == ".ex" || ext == ".exs", named: make(map[int]bool), maybe: make(map[int]bool)}
	matched := make(map[int]bool)
	var fallback *Result
	computed, claimAtCitation := false, false
	for i, token := range tokens {
		if literal, ok := sourceLiteral(token.text); ok && token.line == cited && literal == claim {
			claimAtCitation = true
		}
		call, ok := channelCallAt(tokens, i, localPublish)
		if !ok || scan.phoenix && call.method == "channel" {
			continue
		}
		args, end := sourceArguments(tokens[call.open:])
		if end == 0 {
			continue
		}
		inCall := cited >= token.line && cited <= tokens[call.open+end].line
		near := cited == 0 || cited >= token.line-channelComputedWindow && cited <= tokens[call.open+end].line+channelComputedWindow
		names, maybe, opaque := channelNameArguments(call.receiver, call.method, args)
		for _, token := range maybe {
			scan.maybe[token.index] = true
		}
		for _, name := range names {
			value := name
			if len(name) == 1 {
				if declared := constants[name[0].text]; declared.text != "" {
					value = []sourceToken{declared}
				}
			}
			for _, token := range name {
				scan.named[token.index] = true
			}
			matches, dynamic := matchChannelArgument(value, claim)
			if matches {
				matched[value[0].index] = true
				line := name[0].line
				result := &Result{Status: "valid", NewLocator: &Locator{LineStart: line, LineEnd: line},
					Confidence: 0.60, SuggestedAction: "revalidate"}
				if cited == 0 || inCall || cited == value[0].line {
					return result
				}
				if fallback == nil {
					fallback = result
				}
			}
			computed = computed || dynamic && near
		}
		// `async publish(event: any) {` declares a method; its typed parameters hold no name.
		declaration := call.open+end+1 < len(tokens) && (tokens[call.open+end+1].text == "{" || tokens[call.open+end+1].text == "=>" ||
			tokens[call.open+end+1].text == ":" && call.open+end+2 < len(tokens) && tokens[call.open+end+2].text != "{")
		computed = computed || opaque && near && !declaration
	}
	if fallback != nil && !claimAtCitation {
		return fallback
	}
	for i, token := range tokens {
		if !channelOccurrence(tokens, i, claim) || matched[i] || fallback != nil && token.line != cited {
			continue
		}
		if scan.classify(i, 0) == channelUnknown {
			return &Result{Status: "unsupported", Reason: fmt.Sprintf("line %d names %q in a call shape the check does not know", token.line, claim), SuggestedAction: KeepAsserted}
		}
	}
	switch {
	case fallback != nil:
	case computed:
		// A call that publishes a name the check cannot read sits near the
		// citation: the claim may be that name, whatever else the file says.
		return &Result{Status: "unsupported", Reason: "the broker call uses a computed channel name", SuggestedAction: KeepAsserted}
	case incomplete:
		return &Result{Status: "unsupported", Reason: "the source exceeds the channel check's read limit", SuggestedAction: KeepAsserted}
	}
	return &Result{Status: "unverified", Reason: fmt.Sprintf("no broker name argument supports %q at the citation", claim), SuggestedAction: KeepAsserted}
}

// channelOccurrence reports whether the token is a string literal that spells
// the claim, or the static prefix of a templated or concatenated name.
func channelOccurrence(tokens []sourceToken, i int, claim string) bool {
	literal, ok := sourceLiteral(tokens[i].text)
	if !ok {
		return channelSymbol(tokens, i) && tokens[i].text == claim
	}
	if literal == claim {
		return true
	}
	if channelURIScheme.MatchString(literal) && (strings.HasSuffix(literal, ":"+claim) || strings.HasSuffix(literal, "/"+claim)) {
		// A broker address: queue:order-service, rabbitmq://host/order-service.
		return true
	}
	if prefix, _, cut := strings.Cut(literal, "${"); cut && prefix != "" && strings.HasPrefix(claim, prefix) {
		return true
	}
	if i+1 < len(tokens) && tokens[i+1].text == "+" && literal != "" && strings.HasPrefix(claim, literal) {
		return true
	}
	static := channelStaticPrefix(claim)
	return static != claim && static != "" && strings.HasPrefix(literal, static)
}

// channelSymbol reports whether the token is the name of a Ruby or Elixir
// symbol (`queue: :mailers`): a colon that touches it and stands apart from
// whatever precedes it.
func channelSymbol(tokens []sourceToken, i int) bool {
	if i < 1 || tokens[i-1].text != ":" || !sourceIdentifier.MatchString(tokens[i].text) || tokens[i-1].start+1 != tokens[i].start {
		return false
	}
	if i < 2 {
		return true
	}
	before := tokens[i-2]
	return before.text == ":" || before.start+len(before.text) < tokens[i-1].start
}

// channelStaticPrefix is the claim up to its first placeholder.
func channelStaticPrefix(claim string) string {
	if i := strings.IndexAny(claim, "{<"); i >= 0 {
		return claim[:i]
	}
	return claim
}

type channelGrade uint8

const (
	channelDeny channelGrade = iota + 1
	channelUnknown
)

type channelScan struct {
	tokens       []sourceToken
	bindings     map[int]int // constant value token -> its name token
	localPublish bool
	named, maybe map[int]bool
	file         string
	phoenix      bool // an Elixir file: channel(...) declares a Phoenix channel, not a broker call
}

// classify says whether an occurrence stands in a position that cannot name a
// channel (deny) or in one the check cannot judge (unknown).
func (s *channelScan) classify(j, depth int) channelGrade {
	tokens := s.tokens
	if s.named[j] || s.maybe[j] {
		return channelUnknown
	}
	prev, next := "", ""
	if j > 0 {
		prev = tokens[j-1].text
	}
	if j+1 < len(tokens) {
		next = tokens[j+1].text
	}
	switch prev {
	case "case", "===", "==", "from", "import":
		return channelDeny
	}
	if prev == "=" && j > 1 && tokens[j-2].text == "!" || next == "===" || next == "==" || next == "!" {
		return channelDeny
	}
	if prev == ":" && j > 1 && channelDiscriminator[strings.ToLower(strings.Trim(tokens[j-2].text, "'\""))] && !s.named[j-2] {
		// { type: 'outbound_dial' } tags a message; it names no channel.
		return channelDeny
	}
	if nameIndex, ok := s.bindings[j]; ok && depth == 0 {
		return s.classifyConstant(nameIndex)
	}
	open, ok := enclosingCall(tokens, j)
	if !ok {
		return channelUnknown
	}
	callee := open - 1
	if callee >= 0 && tokens[callee].text == ">" {
		for callee > open-9 && callee > 0 && tokens[callee].text != "<" {
			callee--
		}
		callee--
	}
	if callee < 0 {
		return channelUnknown
	}
	receiver, method := "", strings.ToLower(tokens[callee].text)
	if last := strings.LastIndexByte(method, '.'); last >= 0 {
		receiver, method = method[:last], method[last+1:]
	}
	annotation := callee > 0 && tokens[callee-1].text == "@"
	if method == "channel" && s.phoenix {
		return channelUnknown
	}
	if method == "request" && !channelHTTPReceiver.MatchString(receiver) {
		// NATS nc.request('subject', ...) is a broker call; this is not an HTTP client.
		return channelUnknown
	}
	switch method {
	case "on", "once", "off", "addeventlistener", "removeeventlistener", "addlistener", "removelistener",
		"to", "in", "join", "leave", "of", "except", "require", "import":
		return channelDeny
	case "emit":
		if !channelSender.MatchString(receiver) && !channelClientReceiver.MatchString(receiver) {
			return channelDeny
		}
		return channelUnknown
	case "publish":
		if receiver == "" && s.localPublish {
			return channelDeny
		}
	case "eventpattern", "messagepattern":
		if !annotation {
			return channelDeny
		}
	}
	if channelOtherCall.MatchString(method) && !(channelMethods[method] || annotation && channelAnnotations[method]) {
		return channelDeny
	}
	if channelMethods[method] || annotation && channelAnnotations[method] || channelComposites[method] {
		// A recognized broker call whose name arguments the literal is not in.
		// Under a key the check does not know it may still be the name.
		if !annotation && (prev == ":" || prev == "=") && j > 1 && channelCallLevel(tokens, j, open) && !channelNonNameKeys[strings.ToLower(strings.Trim(tokens[j-2].text, "'\""))] &&
			sourceIdentifier.MatchString(strings.Trim(tokens[j-2].text, "'\"")) {
			return channelUnknown
		}
		return channelDeny
	}
	return channelUnknown
}

// classifyConstant grades a literal bound to a constant by the uses of the
// constant: a constant nothing reads, or one read only in positions that
// cannot name a channel, supports nothing.
func (s *channelScan) classifyConstant(nameIndex int) channelGrade {
	if s.exported(nameIndex) {
		// Another file may read it.
		return channelUnknown
	}
	name := s.tokens[nameIndex].text
	for k, token := range s.tokens {
		if k == nameIndex || token.text != name && !strings.HasSuffix(token.text, "."+name) {
			continue
		}
		if s.classify(k, 1) != channelDeny {
			return channelUnknown
		}
	}
	return channelDeny
}

// channelConstants collects simple, unambiguous constant bindings. The second
// map points from a bound literal to its name token.
func channelConstants(tokens []sourceToken) (map[string]sourceToken, map[int]int) {
	constants := make(map[string]sourceToken)
	bindings := make(map[int]int)
	for i := 0; i+2 < len(tokens); i++ {
		if !sourceIdentifier.MatchString(tokens[i].text) {
			continue
		}
		j := i + 1
		if tokens[j].text == ":" && i > 0 {
			switch tokens[i-1].text {
			case "const", "let", "var", "readonly":
				for j < len(tokens) && j < i+12 && tokens[j].text != "=" && tokens[j].text != ";" {
					j++
				}
			}
		}
		if j+1 >= len(tokens) || tokens[j].text != "=" {
			continue
		}
		value, end := j+1, j+1
		if end+2 < len(tokens) && tokens[end+1].text == "as" && tokens[end+2].text == "const" {
			end += 2
		}
		name := tokens[i].text
		_, duplicate := constants[name]
		_, literal := sourceLiteral(tokens[value].text)
		if duplicate || !literal || !endsChannelConstant(tokens, end) {
			constants[name] = sourceToken{}
			continue
		}
		constants[name] = tokens[value]
		bindings[value] = i
	}
	return constants, bindings
}

func endsChannelConstant(tokens []sourceToken, i int) bool {
	if i+1 == len(tokens) {
		return true
	}
	next := tokens[i+1]
	switch next.text {
	case ";", ",", "}":
		return true
	default:
		// A new statement can follow without a semicolon in JavaScript.
		return next.line > tokens[i].line && next.text != "[" && next.text != "(" &&
			!strings.ContainsRune(".+-*/%&|^<>=?:`", rune(next.text[0]))
	}
}

func hasLocalEmitterPublish(tokens []sourceToken) bool {
	for i := 0; i+2 < len(tokens); i++ {
		var body []sourceToken
		switch {
		case tokens[i].text == "function" && tokens[i+1].text == "publish":
			body = sourceFunctionBody(tokens[i+2:])
		case tokens[i+1].text == "publish":
			if value := sourceBindingValue(tokens, i); value != nil {
				body = sourceCallableBody(value)
			}
		}
		if len(body) > 0 && body[0].text == "return" {
			body = body[1:]
		}
		if len(body) < 3 || !strings.HasSuffix(body[0].text, ".emit") || body[1].text != "(" {
			continue
		}
		_, end := sourceArguments(body[1:])
		if end != 0 && (end == len(body)-2 || end == len(body)-3 && body[len(body)-1].text == ";") {
			return true
		}
	}
	return false
}

// channelNameArguments returns the arguments that name a channel, tokens that
// may name one in a call whose shape is not known, and whether the call holds
// a name the check cannot read at all (a value under a key it does not know, a
// command object): then the claim may be that name.
func channelNameArguments(receiver, method string, args [][]sourceToken) (names [][]sourceToken, maybe []sourceToken, opaque bool) {
	names, maybe = channelKnownNameArguments(receiver, method, args)
	if len(args) > 1 && (args[0][0].text == "ctx" || strings.HasPrefix(args[0][0].text, "context.")) {
		args = args[1:]
	}
	if len(args) == 0 || method == "send" && channelSocket.MatchString(receiver) {
		return names, maybe, false
	}
	fields := args
	if first := args[0]; first[0].text == "{" {
		fields, _ = sourceArguments(first)
	} else if first[0].text == "new" && method == "send" && channelHasToken(first, "{") {
		// A command object: send(new SendMessageCommand({ QueueUrl: ... })).
		return names, maybe, true
	}
	for _, field := range fields {
		if len(field) < 3 || (field[1].text != ":" && field[1].text != "=") {
			continue
		}
		key := strings.ToLower(strings.Trim(field[0].text, "'\""))
		if channelNonNameKeys[key] || channelNameKeys[key] {
			continue
		}
		if _, literal := sourceLiteral(field[2].text); literal && len(field) == 3 {
			maybe = append(maybe, field[2])
			continue
		}
		opaque = true
	}
	return names, maybe, opaque
}

func channelHasToken(tokens []sourceToken, text string) bool {
	for _, token := range tokens {
		if token.text == text {
			return true
		}
	}
	return false
}

var channelNameKeys = map[string]bool{
	"topic": true, "topics": true, "channel": true, "subject": true, "queue": true, "queues": true,
	"exchange": true, "destination": true, "grouptopics": true, "name": true, "topicmessages": true,
}

func channelKnownNameArguments(receiver, method string, args [][]sourceToken) (names [][]sourceToken, maybe []sourceToken) {
	if len(args) > 1 && (args[0][0].text == "ctx" || strings.HasPrefix(args[0][0].text, "context.")) {
		args = args[1:]
	}
	if len(args) == 0 || method == "send" && channelSocket.MatchString(receiver) {
		return nil, nil
	}
	first := args[0]
	if method == "sendcommand" && first[0].text == "[" {
		args, _ = sourceArguments(first)
	}
	switch method {
	case "call", "do", "sendcommand":
		if len(args) < 2 || len(args[0]) != 1 {
			return nil, nil
		}
		command := args[0][0].text
		literal, quoted := sourceLiteral(command)
		if !quoted || command[0] == '`' {
			return nil, nil
		}
		switch strings.ToUpper(literal) {
		case "PUBLISH":
			return args[1:2], nil
		case "SUBSCRIBE", "PSUBSCRIBE":
			return args[1:], nil
		default:
			return nil, nil
		}
	case "bindqueue":
		return args[:min(2, len(args))], nil
	case "eventpattern", "messagepattern":
		if first[0].text == "{" {
			// An object pattern such as { cmd: 'orders' } names no channel the check can read.
			return nil, first
		}
	case "publish":
		// amqplib's default exchange: publish('', 'queue', content).
		if literal, ok := sourceLiteral(first[0].text); ok && literal == "" && len(first) == 1 && len(args) >= 3 {
			return args[1:2], nil
		}
	}
	fields := args
	if first[0].text == "{" {
		fields, _ = sourceArguments(first)
	}
	named := channelNamedFields(method, fields)
	if len(named) != 0 || first[0].text == "{" || (len(first) >= 2 && (first[1].text == ":" || first[1].text == "=")) {
		return named, nil
	}
	if method == "send" && !channelSender.MatchString(receiver) {
		// A client of unknown kind: NestJS, a WebSocket library or a broker.
		return nil, first
	}
	if method == "subscribe" || method == "psubscribe" {
		// Some clients take variadic names. Leave callbacks and options out.
		names := channelNameValues(first)
		for _, arg := range args[1:] {
			if _, ok := sourceLiteral(arg[0].text); ok {
				names = append(names, arg)
			}
		}
		return names, nil
	}
	return channelNameValues(first), nil
}

func channelNamedFields(method string, fields [][]sourceToken) [][]sourceToken {
	var named [][]sourceToken
	for _, field := range fields {
		if len(field) < 3 || (field[1].text != ":" && field[1].text != "=") {
			continue
		}
		switch strings.ToLower(strings.Trim(field[0].text, "'\"")) {
		case "topic", "topics", "channel", "subject", "queue", "queues", "exchange", "destination", "grouptopics":
			named = append(named, channelNameValues(field[2:])...)
		case "value", "name":
			if method == "queue" || method == "exchange" {
				named = append(named, channelNameValues(field[2:])...)
			}
		case "topicmessages":
			// kafkajs sendBatch: topicMessages: [{ topic, messages }]
			items, _ := sourceArguments(field[2:])
			for _, item := range items {
				if item[0].text == "{" {
					inner, _ := sourceArguments(item)
					named = append(named, channelNamedFields(method, inner)...)
				}
			}
		}
	}
	return named
}

func channelNameValues(value []sourceToken) [][]sourceToken {
	if len(value) >= 4 && value[0].text == "[" && value[1].text == "]" && value[3].text == "{" {
		// A Go slice literal: []string{"a", "b"}
		items, _ := sourceArguments(value[3:])
		return items
	}
	if value[0].text == "[" || value[0].text == "{" {
		items, _ := sourceArguments(value)
		return items
	}
	return [][]sourceToken{value}
}

// matchChannelArgument compares a name argument with the claim. computed
// means the argument cannot be read as one literal and the claim is not
// excluded by what can be read of it.
func matchChannelArgument(tokens []sourceToken, claim string) (matches, computed bool) {
	literal := tokens[0].text
	if value, ok := sourceLiteral(literal); ok {
		if prefix, _, cut := strings.Cut(value, "${"); cut {
			return channelPrefix(prefix, claim)
		}
		if len(tokens) == 1 {
			return value == claim, false
		}
		if tokens[1].text == "+" {
			return channelPrefix(value, claim)
		}
		return false, true
	}
	if literal == "new" {
		return false, false
	}
	return false, channelExpression.MatchString(literal) || literal == "("
}

// channelPrefix compares the known start of a name with the claim. A prefix
// that the claim contradicts excludes it.
func channelPrefix(prefix, claim string) (matches, computed bool) {
	if prefix == "" {
		return false, true
	}
	if strings.HasPrefix(claim, prefix) {
		return true, true
	}
	static := channelStaticPrefix(claim)
	if static == claim || !strings.HasPrefix(static, prefix) && !strings.HasPrefix(prefix, static) {
		return false, false
	}
	return false, true
}

// exported reports whether the constant named by the token is visible to
// other files: `export`, `public`, `pub`, `exports.X`, or a capitalised Go name.
func (s *channelScan) exported(nameIndex int) bool {
	name := s.tokens[nameIndex].text
	if strings.HasPrefix(name, "exports.") || strings.HasPrefix(name, "module.exports") {
		return true
	}
	if strings.EqualFold(path.Ext(s.file), ".go") && name != "" && name[0] >= 'A' && name[0] <= 'Z' {
		return true
	}
	line := s.tokens[nameIndex].line
	for k := nameIndex - 1; k >= 0 && k >= nameIndex-6 && s.tokens[k].line == line; k-- {
		switch s.tokens[k].text {
		case "export", "public", "pub":
			return true
		}
	}
	return false
}

// channelCallLevel reports whether the token stands directly in the call's
// argument list or in an object that is its first argument. A literal inside
// an object passed after the first argument, or nested under a key, is data.
func channelCallLevel(tokens []sourceToken, at, open int) bool {
	depth := 0
	for k := at - 1; k > open; k-- {
		switch tokens[k].text {
		case ")", "]", "}":
			depth++
		case "(", "[", "{":
			if depth > 0 {
				depth--
				continue
			}
			return tokens[k].text == "{" && k == open+1
		}
	}
	return true
}
