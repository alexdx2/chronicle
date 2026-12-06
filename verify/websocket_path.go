package verify

import "strings"

// checkWebSocketPath finds a Node WebSocket entry point for the claim: a path
// the upgrade handlers or a WebSocketServer constructor serve. A nil result
// means none; the general route rule then reads the file.
func checkWebSocketPath(content []byte, claim string, cited int) *Result {
	claimParts := endpointParts(claim)
	claimStatic := staticEndpointParts(claimParts)
	bestScore, bestLine := 0, 0
	paths, _ := websocketPaths(tokenizeSource(content))
	for _, token := range paths {
		literal, ok := sourceLiteral(token.text)
		if !ok || !strings.HasPrefix(literal, "/") {
			continue
		}
		score := endpointLiteralScore(literal, true, true, claimParts, claimStatic)
		if score == 0 || score == endpointRootMatch && len(claimParts) != 0 {
			continue
		}
		if token.line == cited {
			return endpointPathMatch(cited)
		}
		if score > bestScore {
			bestScore, bestLine = score, token.line
		}
	}
	if bestLine > 0 {
		return endpointPathMatch(bestLine)
	}
	return nil
}

// blankHTTPOnlyPaths replaces the literals that positively belong to plain
// HTTP with spaces, so the general route rule does not read them as WebSocket
// entry points: a path registered with an HTTP method, a URL comparison outside
// every upgrade handler, and any literal inside a constructor call.
func blankHTTPOnlyPaths(content []byte) []byte {
	tokens := tokenizeSource(content)
	_, upgrades := websocketPaths(tokens)
	imports := websocketImports(tokens)
	out := append([]byte(nil), content...)
	for j, token := range tokens {
		literal, ok := sourceLiteral(token.text)
		if !ok || !strings.HasPrefix(literal, "/") {
			continue
		}
		if !websocketHTTPOnly(tokens, j, upgrades, imports) {
			continue
		}
		for k := token.start; k < token.start+len(token.text); k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
	}
	return out
}

func websocketHTTPOnly(tokens []sourceToken, j int, upgrades websocketUpgrades, imports map[string]bool) bool {
	if open, ok := enclosingCall(tokens, j); ok && open > 0 {
		callee := strings.ToLower(tokens[open-1].text)
		if open > 1 && tokens[open-2].text == "new" {
			// A known HTTP server never takes a WebSocket path. A known WebSocket
			// server is read by websocketPaths, so its other literals are not
			// entry points. Any other constructor stays readable.
			return websocketHTTPConstructor(tokens[open-1].text, imports) || websocketConstructor(tokens[open-1].text, imports)
		}
		method := callee[strings.LastIndexByte(callee, '.')+1:]
		if tokens[j-1].text == "(" && j-1 == open && endpointMethod(method) != "" {
			// A route with an HTTP method, unless the same call opts into WebSocket.
			_, end := sourceArguments(tokens[open:])
			if end > 0 {
				for _, token := range tokens[open : open+end] {
					if strings.Contains(strings.ToLower(token.text), "websocket") {
						return false
					}
				}
			}
			return true
		}
	}
	if upgrades.unread() {
		return false
	}
	// A URL comparison that no upgrade handler contains is plain HTTP.
	if j >= 2 && (tokens[j-1].text == "===" || tokens[j-1].text == "==") && websocketURL(tokens[j-2].text) {
		return true
	}
	if j+2 < len(tokens) && (tokens[j+1].text == "===" || tokens[j+1].text == "==") && websocketURL(tokens[j+2].text) {
		return true
	}
	if j >= 3 && tokens[j-1].text == "(" && strings.HasSuffix(tokens[j-2].text, ".startsWith") && websocketURL(strings.TrimSuffix(tokens[j-2].text, ".startsWith")) {
		return true
	}
	return false
}

// websocketUpgrades says how much of the file's upgrade handling was read.
type websocketUpgrades struct {
	mentioned  bool // the file names the upgrade event
	registered int  // upgrade listeners found
	resolved   int  // upgrade listeners whose body was read
}

// unread reports that an upgrade handler may exist that was not read.
func (u websocketUpgrades) unread() bool {
	return u.mentioned && (u.registered == 0 || u.registered != u.resolved)
}

func websocketPaths(tokens []sourceToken) ([]sourceToken, websocketUpgrades) {
	var paths []sourceToken
	var upgrades websocketUpgrades
	var handlers map[string][]sourceToken
	imports := websocketImports(tokens)
	for i, token := range tokens {
		if literal, ok := sourceLiteral(token.text); ok && literal == "upgrade" {
			upgrades.mentioned = true
		}
		if i+1 == len(tokens) || tokens[i+1].text != "(" {
			continue
		}
		switch {
		case websocketConstructor(token.text, imports) && i > 0 && tokens[i-1].text == "new":
			args, _ := sourceArguments(tokens[i+1:])
			for _, arg := range args {
				if len(arg) == 0 || arg[0].text != "{" {
					continue
				}
				options, _ := sourceArguments(arg)
				for _, option := range options {
					// path: '/relay' and path: '/relay' as const
					if len(option) >= 3 && strings.Trim(option[0].text, "'\"") == "path" && option[1].text == ":" &&
						(len(option) == 3 || option[3].text == "as") {
						paths = append(paths, option[2])
					}
				}
			}
		case strings.HasSuffix(token.text, ".ws"):
			args, _ := sourceArguments(tokens[i+1:])
			if len(args) > 0 && len(args[0]) == 1 {
				paths = append(paths, args[0][0])
			}
		case strings.HasSuffix(token.text, ".on"), strings.HasSuffix(token.text, ".once"), strings.HasSuffix(token.text, ".addListener"):
			args, _ := sourceArguments(tokens[i+1:])
			if len(args) != 2 || len(args[0]) != 1 {
				continue
			}
			if event, ok := sourceLiteral(args[0][0].text); !ok || event != "upgrade" {
				continue
			}
			handler := args[1]
			upgrades.registered++
			var body []sourceToken
			if len(handler) == 1 {
				if handlers == nil {
					handlers = websocketNamedHandlers(tokens)
				}
				body = handlers[handler[0].text]
			} else {
				body = websocketInlineHandler(handler)
			}
			if body != nil {
				upgrades.resolved++
			}
			paths = append(paths, websocketUpgradePaths(body)...)
		}
	}
	return paths, upgrades
}

func websocketNamedHandlers(tokens []sourceToken) map[string][]sourceToken {
	handlers := make(map[string][]sourceToken)
	for i := 0; i+2 < len(tokens); i++ {
		var body []sourceToken
		switch {
		case tokens[i].text == "function" && sourceIdentifier.MatchString(tokens[i+1].text):
			body = sourceFunctionBody(tokens[i+2:])
		case sourceBindingValue(tokens, i) != nil:
			body = sourceCallableBody(sourceBindingValue(tokens, i))
		default:
			continue
		}
		name := tokens[i+1].text
		// An ambiguous local name cannot identify the upgrade handler.
		if _, exists := handlers[name]; exists {
			handlers[name] = nil
		} else {
			handlers[name] = body
		}
	}
	return handlers
}

func websocketInlineHandler(handler []sourceToken) []sourceToken {
	return sourceCallableBody(handler)
}

func websocketConstructor(name string, imports map[string]bool) bool {
	switch name {
	case "WebSocketServer", "ws.WebSocketServer", "WebSocket.Server", "ws.Server", "WebSocket.WebSocketServer":
		return true
	case "Server", "IOServer", "SocketServer":
		// ws and socket.io export a bare Server.
		return imports["ws"] || imports["socket.io"]
	}
	return false
}

// websocketHTTPConstructor reports a constructor that is positively a plain
// HTTP (or TCP) server: a path option of it is not a WebSocket entry point.
func websocketHTTPConstructor(name string, imports map[string]bool) bool {
	switch strings.ToLower(name) {
	case "http.server", "https.server", "http2.server", "net.server", "tls.server":
		return true
	case "server":
		return !imports["ws"] && !imports["socket.io"] && (imports["http"] || imports["https"] || imports["http2"] || imports["net"] ||
			imports["node:http"] || imports["node:https"] || imports["node:http2"] || imports["node:net"])
	}
	return false
}

// websocketImports lists the module names a file imports or requires.
func websocketImports(tokens []sourceToken) map[string]bool {
	imports := make(map[string]bool)
	for i := 1; i < len(tokens); i++ {
		module, ok := sourceLiteral(tokens[i].text)
		if !ok {
			continue
		}
		switch tokens[i-1].text {
		case "from", "import", "require":
			imports[module] = true
		case "(":
			if i >= 2 && (tokens[i-2].text == "require" || tokens[i-2].text == "import") {
				imports[module] = true
			}
		}
	}
	return imports
}

// joinOptionalChains turns `req.url ?. startsWith` tokens into `req.url.startsWith`.
func joinOptionalChains(body []sourceToken) []sourceToken {
	joined := make([]sourceToken, 0, len(body))
	for i := 0; i < len(body); i++ {
		if body[i].text == "?" && len(joined) > 0 && i+1 < len(body) && strings.HasPrefix(body[i+1].text, ".") && body[i+1].text != "." {
			joined[len(joined)-1].text += body[i+1].text
			i++
			continue
		}
		joined = append(joined, body[i])
	}
	return joined
}

func websocketUpgradePaths(body []sourceToken) []sourceToken {
	body = joinOptionalChains(body)
	var paths []sourceToken
	for i := 0; i+2 < len(body); i++ {
		text := body[i].text
		if receiver, ok := strings.CutSuffix(text, ".startsWith"); ok && websocketURL(receiver) &&
			body[i+1].text == "(" && i+3 < len(body) && body[i+3].text == ")" {
			paths = append(paths, body[i+2])
		}
		if websocketURL(text) && (body[i+1].text == "===" || body[i+1].text == "==") {
			paths = append(paths, body[i+2])
		}
		if text == "case" {
			// switch (pathname) { case '/relay': ... } inside the handler
			paths = append(paths, body[i+1])
		}
	}
	return paths
}

func websocketURL(text string) bool {
	name := text[strings.LastIndexByte(text, '.')+1:]
	return name == "url" || name == "pathname"
}
