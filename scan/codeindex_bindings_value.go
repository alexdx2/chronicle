package scan

import (
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/addrname"
)

// Reading the value of a deploy binding (spec W7 B5): is it an address, and whom does it name.

var (
	// ${NAME}, ${NAME:-default}, ${NAME-default}, ${NAME:?msg}, $NAME (compose / dotenv interpolation)
	interpBraceRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?+=])([^}]*))?\}`)
	interpBareRe  = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)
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

// bindingTarget is addrname's one test of an address value (every origin of a binding asks it).
func bindingTarget(varName, value string) (string, bool) {
	return addrname.BindingTarget(varName, value)
}
