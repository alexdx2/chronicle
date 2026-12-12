package graph

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// SDK integrations: a file that imports a vendor's client package and uses what it imported calls the
// vendor's API host. The call is an http_call fact with the literal https address of the host, so the
// resolver mints the host the way it does for any literal address. Packages and hosts are rows of
// calls.sdk_hosts in the lexicon.

var (
	sdkImportRe  = regexp.MustCompile(`(?s)\bimport\s+(type\s+)?(?:([A-Za-z_$][\w$]*)\s*,?\s*)?(?:\*\s*as\s+([A-Za-z_$][\w$]*)|\{([^}]*)\})?\s*from\s*['"]([^'"\n]+)['"]`)
	sdkRequireRe = regexp.MustCompile(`(?s)\b(?:const|let|var)\s+(?:([A-Za-z_$][\w$]*)|\{([^}]*)\})\s*(?::[^=]+)?=\s*(?:await\s+)?require\(\s*['"]([^'"\n]+)['"]\s*\)`)
	typePosRe    = regexp.MustCompile(`(?:[:<|&]|\b(?:as|extends|implements|satisfies|keyof))\s*$`)
)

// sdkHostsOf returns the hosts of the package a specifier names (the longest key that equals it or is
// the head of its path).
func sdkHostsOf(hosts map[string][]string, spec string) []string {
	best := ""
	for k := range hosts {
		if (spec == k || strings.HasPrefix(spec, k+"/")) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return nil
	}
	return hosts[best]
}

type sdkBinding struct {
	name string
	spec string
}

// sdkBindings reads the names a file binds from the SDK packages: default, namespace and named imports
// (not `import type`, not a `type` specifier) and `require`.
func sdkBindings(src string, hosts map[string][]string) []sdkBinding {
	var out []sdkBinding
	add := func(name, spec string) {
		if name != "" && sdkHostsOf(hosts, spec) != nil {
			out = append(out, sdkBinding{name, spec})
		}
	}
	named := func(list, spec string, requireForm bool) {
		for _, part := range strings.Split(list, ",") {
			part = strings.TrimSpace(part)
			if part == "" || strings.HasPrefix(part, "type ") {
				continue
			}
			sep := " as "
			if requireForm {
				sep = ":"
			}
			if i := strings.LastIndex(part, sep); i >= 0 {
				part = part[i+len(sep):]
			}
			add(strings.TrimSpace(part), spec)
		}
	}
	for _, m := range sdkImportRe.FindAllStringSubmatch(src, -1) {
		if m[1] != "" {
			continue
		}
		add(m[2], m[5])
		add(m[3], m[5])
		named(m[4], m[5], false)
	}
	for _, m := range sdkRequireRe.FindAllStringSubmatch(src, -1) {
		add(m[1], m[3])
		named(m[2], m[3], true)
	}
	return out
}

// sdkFirstUse is the line of the first use of a binding: it is constructed, called, or has a member
// accessed. An import, a comment and a type position are no use.
func sdkFirstUse(lines []string, name string) int {
	re := regexp.MustCompile(`(?:^|[^\w$.])(` + regexp.QuoteMeta(name) + `)\s*(?:\(|\.|\?\.|<[^<>;]*>\s*\()`)
	for i, line := range lines {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "//") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "/*") {
			continue
		}
		for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
			prefix := strings.TrimRight(line[:m[2]], " \t")
			if typePosRe.MatchString(prefix) || declBeforeRe.MatchString(line[:m[2]]) {
				continue
			}
			return i + 1
		}
	}
	return 0
}

// sdkCallFacts adds, to a code file that imports a vendor SDK and uses it, one http_call fact per host of
// the package, at the line of the first use.
func (g *Graph) sdkCallFacts(file string, covered map[string]bool, files []fileFacts, idx map[string]int, seen map[string]bool) []fileFacts {
	c := g.lex().Calls
	if len(c.SDKHosts) == 0 || !containsStr(c.SDKExts, strings.ToLower(path.Ext(file))) || isNonCallSiteFile(file) {
		return files
	}
	src, ok := g.readSourceForConfig(file)
	if !ok || !strings.Contains(src, "from") && !strings.Contains(src, "require") {
		return files
	}
	if code, _ := g.lex().SourceSkip([]byte(src)); code != "" || g.lex().IsGenerated(file, src[:minInt(len(src), 2048)]) {
		return files
	}
	binds := sdkBindings(src, c.SDKHosts)
	if len(binds) == 0 {
		return files
	}
	blanked := sdkImportRe.ReplaceAllStringFunc(src, blankKeepingLines)
	blanked = sdkRequireRe.ReplaceAllStringFunc(blanked, blankKeepingLines)
	lines := strings.Split(blanked, "\n")
	orig := strings.Split(src, "\n")
	type hit struct {
		host, spec string
		line       int
	}
	var hits []hit
	for _, b := range binds {
		line := sdkFirstUse(lines, b.name)
		if line == 0 {
			continue
		}
		for _, h := range sdkHostsOf(c.SDKHosts, b.spec) {
			hits = append(hits, hit{h, b.spec, line})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].line != hits[j].line {
			return hits[i].line < hits[j].line
		}
		return hits[i].host < hits[j].host
	})
	for _, h := range hits {
		key := file + "\x00sdk\x00" + h.host
		if seen[key] {
			continue
		}
		seen[key] = true
		i, hasFacts := idx[file]
		if !hasFacts {
			if !covered[file] {
				continue
			}
			files = append(files, fileFacts{filePath: file})
			i = len(files) - 1
			idx[file] = i
		}
		files[i].facts = append(files[i].facts, Fact{
			Kind: "http_call", FromType: "provider", Target: "https://" + h.host,
			Origin: callSiteOrigin, Line: h.line, EvidenceText: clipText(strings.TrimSpace(orig[h.line-1])), Confidence: 1.0,
			Note: "SDK client of " + h.spec,
		})
	}
	return files
}

func blankKeepingLines(m string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		return ' '
	}, m)
}
