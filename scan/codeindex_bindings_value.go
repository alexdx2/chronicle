package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// Reading the value of a deploy binding (spec W7 B5): is it an address, and whom does it name.

var (
	// ${NAME}, ${NAME:-default}, ${NAME-default}, ${NAME:?msg}, $NAME (compose / dotenv interpolation)
	interpBraceRe   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?+=])([^}]*))?\}`)
	interpBareRe    = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)
	templatePieceRe = regexp.MustCompile(`\{\{[^}]*\}\}|\$\{[^}]*\}`)
	hostPortRe      = regexp.MustCompile(`:(?:\d+|\$\{[^}]*\}|\{\{[^}]*\}\})$`)
	bareHostRe      = regexp.MustCompile(`^[A-Za-z0-9._-]+(?::\d+)?$`)
)

// interpolate fills in ${NAME[:-default]} from vars. A name vars lacks and a form without a
// default stay as written.
func interpolate(v string, vars map[string]string) string {
	v = interpBraceRe.ReplaceAllStringFunc(v, func(m string) string {
		sub := interpBraceRe.FindStringSubmatch(m)
		name, op, def := sub[1], sub[2], sub[3]
		if val, ok := vars[name]; ok && (val != "" || !strings.HasPrefix(op, ":")) {
			return val
		}
		if op == ":-" || op == "-" {
			return def
		}
		return m
	})
	return interpBareRe.ReplaceAllStringFunc(v, func(m string) string {
		if val, ok := vars[m[1:]]; ok {
			return val
		}
		return m
	})
}

// bindingTarget reads an environment value. ok is false when the value is no address of a
// service: a plain word, a path, a number, a database or file URL, a loopback host. target is
// the name of the unit or host it names ("" when the host is a template nothing fills in).
func bindingTarget(varName, value string) (target string, ok bool) {
	lx := lexicon.Default()
	v := strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"'`))
	if v == "" || strings.ContainsAny(templatePieceRe.ReplaceAllString(v, "X"), " \t\n") {
		return "", false
	}
	rest := v
	if i := strings.Index(v, "://"); i > 0 {
		if !lx.DeployWord("address_schemes", strings.ToLower(v[:i])) {
			return "", false
		}
		rest = v[i+3:]
	} else {
		if !lx.AddressVar(varName) || !bareHostRe.MatchString(templatePieceRe.ReplaceAllString(v, "x")) || strings.HasPrefix(v, "/") {
			return "", false
		}
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	rest = hostPortRe.ReplaceAllString(rest, "")
	host := strings.ToLower(strings.TrimSpace(rest))
	if host == "" || lx.DeployWord("loopback_hosts", host) {
		return "", false
	}
	return hostUnitName(host), true
}

// hostUnitName is the name of what a host stands for: the first label of a host inside the
// cluster (service.namespace.svc.cluster.local, service.namespace, name.zone.internal), the whole
// host otherwise. A name that still holds a template piece names nothing.
func hostUnitName(host string) string {
	lx := lexicon.Default()
	name := host
	if suf := lx.InternalHostSuffix(host); suf != "" {
		name = strings.TrimSuffix(host, suf)
		if i := strings.IndexByte(name, '.'); i >= 0 {
			name = name[:i]
		}
	}
	if name == "" || strings.ContainsAny(name, "{$}") {
		return ""
	}
	return name
}
