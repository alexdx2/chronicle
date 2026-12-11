package scan

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/graph"
)

// The config pass reads the places where a service address is configured, in
// whatever technology the repository uses: Spring/Ktor/Helm/generic YAML,
// TOML, .properties, HOCON, and the default written next to an environment
// variable read in code (os.getenv("X", "http://host"), ENV.fetch, env(),
// Variable.get, unwrap_or, ${X:http://host}). Every value that is an absolute
// http(s) URL becomes an entry keyed by its config key or variable name; the
// resolver and the prompt treat all entries alike.

// isGenericConfigFile: application*/bootstrap* config (yml, yaml, properties,
// conf), Helm values*.yaml, config/settings files, any .properties file.
func isGenericConfigFile(p string) bool {
	lower := strings.ToLower(path.Base(p))
	ext := path.Ext(lower)
	stem := strings.TrimSuffix(lower, ext)
	switch ext {
	case ".properties":
		return true
	case ".conf":
		return strings.HasPrefix(stem, "application") || strings.HasPrefix(stem, "reference")
	case ".config":
		return stem == "web" || stem == "app" || strings.HasPrefix(stem, "web.") || strings.HasPrefix(stem, "app.")
	case ".yml", ".yaml":
		return strings.HasPrefix(stem, "application") || strings.HasPrefix(stem, "bootstrap") ||
			strings.HasPrefix(stem, "values") || genericConfigStem(stem) || inConfigDir(p)
	case ".toml", ".json":
		return genericConfigStem(stem) && !strings.HasPrefix(stem, "package") && !strings.HasPrefix(stem, "tsconfig") ||
			inConfigDir(p) && !strings.HasPrefix(stem, "package") && !strings.HasPrefix(stem, "tsconfig")
	}
	return false
}

func genericConfigStem(stem string) bool {
	for _, p := range []string{"config", "settings", "services", "endpoints", "local.settings"} {
		if stem == p || strings.HasPrefix(stem, p+".") || strings.HasPrefix(stem, p+"-") || strings.HasPrefix(stem, p+"_") {
			return true
		}
	}
	return false
}

func inConfigDir(p string) bool {
	d := strings.ToLower(path.Dir(p))
	for _, c := range []string{"config", "configs", "conf", "settings", "etc"} {
		if d == c || strings.HasSuffix(d, "/"+c) {
			return true
		}
	}
	return false
}

// isEnvDefaultSource is a source file in a language the env-default reader knows.
func isEnvDefaultSource(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".py", ".go", ".rb", ".php", ".rs", ".java", ".kt", ".kts", ".scala", ".cs", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
	default:
		return false
	}
	lower := strings.ToLower(p)
	return !strings.HasSuffix(lower, ".d.ts") && !strings.Contains(lower, "node_modules/") &&
		!strings.Contains(lower, "_test.") && !strings.Contains(lower, ".spec.") && !strings.Contains(lower, ".test.") &&
		!strings.Contains(lower, "/test/") && !strings.Contains(lower, "/tests/")
}

var (
	// ${KEY:default} / ${KEY:-default} with a URL default, in config and in code
	placeholderURLRe = regexp.MustCompile(`\$\{\s*([A-Za-z0-9_.\-]+)\s*:-?\s*(https?://[^}\s"']+)\s*\}`)
	// an environment read: the name is a quoted UPPER_SNAKE literal or process.env.NAME
	envReadRe = regexp.MustCompile(`(?i:getenv|environ|\bENV\b|\benv\s*\(|\bconfig\s*\(|Variable\.get|GetEnvironmentVariable|env::var)[^"'` + "`" + `]{0,40}["'` + "`" + `]([A-Z][A-Z0-9_]{2,})["'` + "`" + `]|process\.env\.([A-Z][A-Z0-9_]{2,})|process\.env\[\s*["']([A-Z][A-Z0-9_]{2,})["']\s*\]|Variable\.get\(\s*["']([a-z][a-z0-9_]{4,})["']`)
	// an identifier assigned at the start of a line: NAME = , const NAME = , val name = , NAME :=
	// a variable named like a channel, and a plain-name string default
	channelEnvNameRe = regexp.MustCompile(`(?i)(?:topic|queue|stream|subject|channel|exchange)`)
	plainLitRe       = regexp.MustCompile("[\"'`]([A-Za-z0-9][A-Za-z0-9._\\-/:+#*>]{1,119})[\"'`]")
	assignedNameRe   = regexp.MustCompile(`^\s*(?:export\s+)?(?:(?:const|let|var|val|final|static|public|private|readonly|String)\s+)*([A-Za-z_][A-Za-z0-9_]*)\s*(?::=|=|:\s)`)
	// names that say "this is an address"
	addressNameRe = regexp.MustCompile(`(?i)(?:url|uri|host|endpoint|address|base|api)$`)
	urlLitRe      = regexp.MustCompile("[\"'`](https?://[^\"'`\\s)]+)[\"'`]")
	envHintRe     = regexp.MustCompile(`(?i)getenv|environ|\bENV\b|\benv\s*\(|\bconfig\s*\(|Variable\.get|process\.env|env::var`)
)

// parseGenericConfig reads one config file by extension.
func parseGenericConfig(t *graph.ConfigHosts, file string, body []byte) {
	switch strings.ToLower(path.Ext(file)) {
	case ".yml", ".yaml":
		dec := yaml.NewDecoder(bytes.NewReader(body))
		for i := 0; i < 8; i++ { // a multi-document file; bound it
			var v any
			if err := dec.Decode(&v); err != nil {
				break
			}
			flattenConfig(t, file, "", v)
		}
	case ".json":
		parseAppsettings(t, file, body)
	case ".toml":
		var v map[string]any
		if _, err := toml.Decode(string(body), &v); err == nil {
			flattenConfig(t, file, "", v)
		}
	case ".properties":
		parseProperties(t, file, body)
	case ".config":
		parseXMLAppSettings(t, file, body)
	case ".conf":
		parseHocon(t, file, body)
	}
	for _, m := range placeholderURLRe.FindAllSubmatch(body, -1) {
		t.Add(string(m[1]), string(m[2]), file)
	}
}

// flattenConfig walks decoded YAML/TOML and adds "a.b.c" -> URL entries; a
// "${VAR:default}" value is added under the variable name too.
func flattenConfig(t *graph.ConfigHosts, file, prefix string, v any) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flattenConfig(t, file, key, x[k])
		}
	case map[any]any:
		m := map[string]any{}
		for k, val := range x {
			m[fmt.Sprint(k)] = val
		}
		flattenConfig(t, file, prefix, m)
	case []any:
		for i, e := range x {
			flattenConfig(t, file, fmt.Sprintf("%s.%d", prefix, i), e)
		}
	case string:
		t.Add(prefix, unwrapPlaceholder(x), file)
	}
}

// unwrapPlaceholder turns "${VAR:default}" / "${VAR:-default}" into the default.
func unwrapPlaceholder(s string) string {
	s = strings.TrimSpace(s)
	if m := placeholderURLRe.FindStringSubmatch(s); m != nil && strings.HasPrefix(s, "${") && strings.HasSuffix(s, "}") {
		return m[2]
	}
	return s
}

// parseProperties reads key=value and key: value lines of a .properties file.
func parseProperties(t *graph.ConfigHosts, file string, body []byte) {
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i <= 0 {
			continue
		}
		k, v := strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
		t.Add(k, unwrapPlaceholder(strings.Trim(v, `"'`)), file)
	}
}

// parseHocon reads a HOCON/.conf file line by line, tracking the nesting of
// `name {` blocks, so a Ktor/Akka/Play style config gives dotted keys.
func parseHocon(t *graph.ConfigHosts, file string, body []byte) {
	var stack []string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if i := strings.Index(line, "//"); i == 0 {
			continue
		}
		if line == "" || line[0] == '#' {
			continue
		}
		if line == "}" || strings.HasPrefix(line, "}") {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if strings.HasSuffix(line, "{") {
			name := strings.Trim(strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(line, "{"), "=")), `"`)
			stack = append(stack, name)
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i <= 0 {
			continue
		}
		k, v := strings.Trim(strings.TrimSpace(line[:i]), `"`), strings.TrimSpace(line[i+1:])
		v = strings.TrimSuffix(v, ",")
		v = strings.Trim(v, `"`)
		key := k
		if len(stack) > 0 {
			key = strings.Join(stack, ".") + "." + k
		}
		t.Add(key, unwrapPlaceholder(v), file)
	}
}

// parseEnvDefaults finds an environment read followed by an absolute URL
// literal (its default) within two lines, in any language, and adds the
// variable name as the key.
func parseEnvDefaults(t *graph.ConfigHosts, file string, body []byte) {
	for _, m := range placeholderURLRe.FindAllSubmatch(body, -1) {
		t.Add(string(m[1]), string(m[2]), file) // @Value("${catalog.url:http://host}")
	}
	if !envHintRe.Match(body) {
		return
	}
	lines := strings.Split(string(body), "\n")
	for i, l := range lines {
		if !envHintRe.MatchString(l) {
			continue
		}
		win := l
		if i+1 < len(lines) {
			win += " " + lines[i+1]
		}
		m := envReadRe.FindStringSubmatchIndex(win)
		if m == nil {
			continue
		}
		name := ""
		for g := 1; g <= 4; g++ {
			if m[2*g] >= 0 {
				name = win[m[2*g]:m[2*g+1]]
				break
			}
		}
		rest := win[m[1]:]
		// One read, one default: the text a read's default is looked for in ends where the next read begins,
		// on the same line or the one after it.
		if next := envReadRe.FindStringIndex(rest); next != nil {
			rest = rest[:next[0]]
		}
		// A read that has a literal after it on its own line has its default there: the next line is another
		// setting (`clientId: process.env.CLIENT_ID ?? "web",` over `redirectUri: "https://..."`). The line
		// after is asked only for a default wrapped onto it.
		if m[1] <= len(l) {
			if own := win[m[1]:len(l)]; len(own) < len(rest) && plainLitRe.MatchString(own) {
				rest = own
			}
		}
		if channelEnvNameRe.MatchString(name) {
			// ORDERS_TOPIC = os.getenv("ORDERS_TOPIC", "orders"): the default is the channel
			if lit := plainLitRe.FindStringSubmatch(rest); lit != nil && !strings.Contains(lit[1], "://") {
				t.Add(name, lit[1], file)
				if a := assignedNameRe.FindStringSubmatch(l); a != nil && a[1] != name && channelEnvNameRe.MatchString(a[1]) {
					t.AddAlias(a[1], name, lit[1], file)
				}
				continue
			}
		}
		if u := urlLitRe.FindStringSubmatch(rest); u != nil && name != "" {
			t.Add(name, u[1], file)
			// CATALOG_API_URL = os.getenv("x", "http://..."): the constant the
			// rest of the code uses is a name for the same address
			if a := assignedNameRe.FindStringSubmatch(l); a != nil && a[1] != name && addressNameRe.MatchString(a[1]) {
				t.AddAlias(a[1], name, u[1], file)
			}
		}
	}
}

var xmlAddRe = regexp.MustCompile(`<add\s+[^>]*?key\s*=\s*"([^"]+)"[^>]*?value\s*=\s*"([^"]*)"`)

// parseXMLAppSettings reads <add key="" value=""/> of web.config / app.config.
func parseXMLAppSettings(t *graph.ConfigHosts, file string, body []byte) {
	src := regexp.MustCompile(`(?s)<!--.*?-->`).ReplaceAll(body, nil)
	for _, m := range xmlAddRe.FindAllSubmatch(src, -1) {
		t.Add(string(m[1]), string(m[2]), file)
	}
}
