package manifestkind

import (
	"net"
	"regexp"
	"sort"
	"strings"
)

// ExternalClass says what an external name on a diagram is, so a view can
// drop what is not worth a box and say plainly what the rest could not be
// resolved to.
type ExternalClass string

const (
	// ExternalNoise is a code identifier, not a system: a class of the same
	// repo, a camelCase name, a config variable such as apiUrl.
	ExternalNoise ExternalClass = "noise"
	// ExternalVendor is a known third-party product (api.stripe.com).
	ExternalVendor ExternalClass = "vendor"
	// ExternalOutside is a system of the organisation that no scanned repo
	// declares (erp.acme.internal, pricing-api).
	ExternalOutside ExternalClass = "outside the fleet"
	// ExternalUnresolved is everything else: public hosts that are not a
	// known vendor, IP addresses, odd strings.
	ExternalUnresolved ExternalClass = "unresolved"
)

// ExternalOpts carries what the caller knows beyond the builtin rules.
type ExternalOpts struct {
	Vendors          []string        // extra vendor tokens (lower-case)
	InternalSuffixes []string        // ".corp.example", ".internal"
	LocalNames       map[string]bool // class/file base names of the same repo (lower-case)
}

var builtinVendors = []string{
	"salesforce", "sap", "stripe", "sentry", "posthog", "azure", "aws", "amazonaws",
	"google", "googleapis", "gcp", "slack", "twilio", "okta", "auth0", "github",
	"gitlab", "atlassian", "jira", "confluence", "datadog", "newrelic", "pagerduty",
	"mailgun", "sendgrid", "telnyx", "openai", "anthropic", "hubspot", "zendesk",
	"intercom", "segment", "mixpanel", "amplitude", "cloudflare", "vercel", "netlify",
	"heroku", "fly.io", "digitalocean", "mongodb", "atlas", "snowflake", "databricks",
	"paypal", "adyen", "klarna", "braintree",
}

var publicTLDs = map[string]bool{
	"com": true, "net": true, "org": true, "io": true, "dev": true, "app": true,
	"cloud": true, "ai": true, "co": true, "uk": true, "de": true, "pl": true, "se": true,
}

var (
	identifierRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
	innerUpperRe  = regexp.MustCompile(`[a-z][A-Z]`)
	configVarRe   = regexp.MustCompile(`(?i)^[a-z][a-z0-9_]*(url|uri|host|endpoint)$`)
	serviceLikeRe = regexp.MustCompile(`^[a-z0-9]+([-.][a-z0-9]+)*$`)
	labelSplitter = func(r rune) bool { return r == '.' || r == '-' }
)

// BuiltinVendors returns a sorted copy of the builtin vendor tokens.
func BuiltinVendors() []string {
	out := append([]string(nil), builtinVendors...)
	sort.Strings(out)
	return out
}

// ClassifyExternal applies the rules in order: noise, vendor, outside the
// fleet, unresolved.
func ClassifyExternal(name string, opts ExternalOpts) ExternalClass {
	name = strings.TrimSpace(name)
	lower := strings.ToLower(name)
	if isNoise(name, lower, opts) {
		return ExternalNoise
	}
	host := hostOf(lower)
	if isVendor(host, opts.Vendors) {
		return ExternalVendor
	}
	if net.ParseIP(host) != nil {
		return ExternalUnresolved
	}
	for _, s := range opts.InternalSuffixes {
		if s = strings.ToLower(s); s != "" && strings.HasSuffix(host, s) {
			return ExternalOutside
		}
	}
	if serviceLikeRe.MatchString(host) && !publicTLDs[lastLabel(host)] {
		return ExternalOutside
	}
	return ExternalUnresolved
}

func isNoise(name, lower string, opts ExternalOpts) bool {
	if opts.LocalNames[lower] {
		return true
	}
	if isVendorToken(lower, opts.Vendors) {
		return false
	}
	if identifierRe.MatchString(name) && innerUpperRe.MatchString(name) {
		return true
	}
	if strings.ContainsAny(name, ".-:/") {
		return false
	}
	return configVarRe.MatchString(name)
}

// hostOf strips scheme, userinfo, path and port from a lower-cased name.
func hostOf(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return h
	}
	return s
}

func lastLabel(host string) string {
	return host[strings.LastIndex(host, ".")+1:]
}

func isVendor(host string, extra []string) bool {
	labels := strings.FieldsFunc(host, labelSplitter)
	match := func(tokens []string) bool {
		for _, t := range tokens {
			if t == "" {
				continue
			}
			if strings.Contains(t, ".") {
				if host == t || strings.HasSuffix(host, "."+t) {
					return true
				}
				continue
			}
			if hasLabelRun(labels, strings.FieldsFunc(t, labelSplitter)) {
				return true
			}
		}
		return false
	}
	lowered := make([]string, len(extra))
	for i, e := range extra {
		lowered[i] = strings.ToLower(e)
	}
	return match(builtinVendors) || match(lowered)
}

// hasLabelRun reports whether run appears as consecutive labels, so a
// dashed token such as vendor-x matches the labels vendor, x.
func hasLabelRun(labels, run []string) bool {
	for i := 0; i+len(run) <= len(labels); i++ {
		j := 0
		for j < len(run) && labels[i+j] == run[j] {
			j++
		}
		if j == len(run) {
			return true
		}
	}
	return false
}

// isVendorToken reports whether the whole lower-cased name is a vendor
// token, so brand spellings such as GitHub or PagerDuty are not mistaken
// for camelCase identifiers.
func isVendorToken(lower string, extra []string) bool {
	for _, t := range builtinVendors {
		if lower == t {
			return true
		}
	}
	for _, t := range extra {
		if lower == strings.ToLower(t) {
			return true
		}
	}
	return false
}
