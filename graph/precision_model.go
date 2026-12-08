package graph

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/srccomment"
)

// Data models that are no persisted models, and channels that are no channels
// (spec W4 items 6 and 7). Each check reads the declaration or the use in the
// fact's own file and says what it saw.

var (
	pyClassHeadRe   = regexp.MustCompile(`(?m)^class\s+(\w+)\s*(?:\(([^)]*)\))?\s*:`)
	pyMetaFlagRe    = regexp.MustCompile(`(?m)^\s+(abstract|proxy)\s*=\s*True\b`)
	pyDeclBaseCall  = regexp.MustCompile(`(?m)^(\w+)\s*(?::[^=\n]+)?=\s*(?:\w+\.)*declarative_base\s*\(`)
	javaPersistence = regexp.MustCompile(`@(?:Entity|Table|Document|Node|RelationshipProperties|Container|MongoEntity|Embeddable|MappedSuperclass)\b`)
)

// pyNonModelBases are base classes whose subclasses are no table or collection:
// validation schemas, settings, typed dicts, and the declarative base itself.
var pyNonModelBases = map[string]string{
	"BaseModel": "a pydantic schema (BaseModel subclass)", "BaseSettings": "a settings class (BaseSettings subclass)",
	"TypedDict": "a TypedDict", "NamedTuple": "a NamedTuple", "Protocol": "a Protocol",
	"DeclarativeBase": "the declarative base class, not a table", "DeclarativeBaseNoMeta": "the declarative base class, not a table",
}

// precisionModel says why a `model` fact names no persisted model ("" when it
// does or when nothing shows otherwise).
func (g *Graph) precisionModel(filePath, name string) string {
	ext := strings.ToLower(path.Ext(filePath))
	if ext != ".py" && ext != ".java" && ext != ".kt" && ext != ".kts" {
		return ""
	}
	if i := strings.LastIndexAny(name, ".:/"); i >= 0 {
		name = name[i+1:]
	}
	if !bareIdentRe.MatchString(name) {
		return ""
	}
	raw, ok := g.readSourceForConfig(filePath)
	if !ok {
		return ""
	}
	src := string(srccomment.Strip(filePath, []byte(raw)))
	switch ext {
	case ".py":
		return pyNonModel(src, name, 0)
	default:
		return jvmNonModel(src, name)
	}
}

func pyNonModel(src, name string, depth int) string {
	if depth > 6 {
		return ""
	}
	if m := pyDeclBaseCall.FindStringSubmatch(src); m != nil && m[1] == name {
		return "the declarative base (declarative_base()), not a table"
	}
	var head []int
	for _, m := range pyClassHeadRe.FindAllStringSubmatchIndex(src, -1) {
		if src[m[2]:m[3]] == name {
			head = m
			break
		}
	}
	if head == nil {
		return ""
	}
	bases := ""
	if head[4] >= 0 {
		bases = src[head[4]:head[5]]
	}
	// the body: up to the next top-level statement
	body := src[head[1]:]
	if m := regexp.MustCompile(`(?m)^\S`).FindStringIndex(body); m != nil {
		body = body[:m[0]]
	}
	// Django: Meta.abstract / Meta.proxy
	if i := strings.Index(body, "class Meta"); i >= 0 {
		meta := body[i:]
		if m := pyMetaFlagRe.FindStringSubmatch(meta); m != nil {
			return "a Django model with Meta." + m[1] + " = True: no table of its own"
		}
	}
	hasTable := regexp.MustCompile(`\btable\s*=\s*True\b`).MatchString(bases)
	for _, b := range strings.Split(bases, ",") {
		b = strings.TrimSpace(b)
		if strings.Contains(b, "=") {
			continue // keyword argument (table=True, metaclass=...)
		}
		last := b[strings.LastIndex(b, ".")+1:]
		if why, ok := pyNonModelBases[last]; ok {
			return why
		}
		if last == "SQLModel" && !hasTable {
			return "a SQLModel schema without table=True"
		}
		if last != "" && last != name && bareIdentRe.MatchString(last) {
			// a table built on the declarative base is a table: only a schema's
			// subclass is a schema
			if why := pyNonModel(src, last, depth+1); why != "" && !strings.HasPrefix(why, "the declarative base") {
				return strings.TrimSuffix(why, ".") + " (through " + last + ")"
			}
		}
	}
	return ""
}

func jvmNonModel(src, name string) string {
	declRe := regexp.MustCompile(`(?m)^[ \t]*((?:(?:public|private|protected|static|final|abstract|open|data|internal|sealed)\s+)*)(class|record|interface|enum)\s+` + regexp.QuoteMeta(name) + `\b`)
	m := declRe.FindStringSubmatchIndex(src)
	if m == nil {
		return ""
	}
	// the annotations above the declaration: back to the previous statement end
	from := m[0] - 700
	if from < 0 {
		from = 0
	}
	window := src[from:m[0]]
	if i := strings.LastIndexAny(window, ";}"); i >= 0 {
		window = window[i+1:]
	}
	head := window + src[m[0]:m[1]]
	switch {
	case regexp.MustCompile(`@Embeddable\b`).MatchString(head):
		return "a JPA @Embeddable: a value inside another entity's table, no table of its own"
	case regexp.MustCompile(`@MappedSuperclass\b`).MatchString(head):
		return "a JPA @MappedSuperclass: a base of entities, no table of its own"
	case src[m[4]:m[5]] == "record" && !javaPersistence.MatchString(head):
		return "a record with no persistence annotation: a DTO, not a model"
	}
	return ""
}

// ---- channels ----

var (
	pascalTypeRe    = regexp.MustCompile(`^(?:[a-z][a-z0-9_]*\.)*[A-Z][A-Za-z0-9]*$`)
	settingsAttrRe  = regexp.MustCompile(`(?i)^(?:self\.|this\.)?(?:settings|config|cfg|conf|options|opts|props|properties|env)\.[A-Za-z_][\w.]*$`)
	typeRoutedLibRe = regexp.MustCompile(`MassTransit|NServiceBus|Rebus|Wolverine|Brighter`)
	stringLitRe     = regexp.MustCompile("\"(?:[^\"\\\\\\n]|\\\\.)*\"|'(?:[^'\\\\\\n]|\\\\.)*'|`[^`]*`")
)

// isSettingsAttr says a channel name is written as an attribute of a settings
// object (settings.damage_reported_topic).
func isSettingsAttr(name string) bool { return settingsAttrRe.MatchString(strings.TrimSpace(name)) }

// precisionChannel decides on a channel name the resolver settled (name; raw is
// what the fact wrote): a rename another name stands for, or a drop when the
// name is a message class, a task name nothing routes, or a settings attribute
// nothing defines. fromConfig says the name was read from configuration or a
// constant (those are taken as written).
func (g *Graph) precisionChannel(filePath, raw, name string, fromConfig bool, origin string) (string, bool) {
	c := g.domainConfig
	if c != nil {
		for _, r := range c.ChannelRenames {
			if r.From != name && r.From != raw {
				continue
			}
			if r.Scope != "" && r.Scope != filePath {
				continue
			}
			if r.To == "" {
				g.precisionResolve(filePath, OutcomeDropped, CodeChRenameDrop, "channel "+name, r.Reason+" ("+r.SiteFile+":"+r.SiteLn+")")
				return name, true
			}
			g.precisionResolve(filePath, OutcomeRewritten, CodeChRenamed, "channel "+name, fmt.Sprintf("is called %s: %s (%s:%s)", r.To, r.Reason, r.SiteFile, r.SiteLn))
			return r.To, false
		}
	}
	if fromConfig || origin == configUseOrigin {
		return name, false
	}
	if g.precisionChannelSite(filePath, raw, name) {
		return name, true
	}
	if isSettingsAttr(name) {
		g.precisionResolve(filePath, OutcomeDropped, CodeChSettingsAttr, "channel "+name, "an attribute of a settings object that no settings default or env file defines")
		return name, true
	}
	if !pascalTypeRe.MatchString(name) || len(name) < 3 {
		return name, false
	}
	src, ok := g.readSourceForConfig(filePath)
	if !ok || typeRoutedLibRe.MatchString(src) {
		return name, false
	}
	last := name[strings.LastIndex(name, ".")+1:]
	// a quoted literal that is the name says the code names a channel so
	for _, lit := range stringLitRe.FindAllString(src, -1) {
		l := strings.Trim(lit, "\"'`")
		if l == name || l == last || l == raw {
			return name, false
		}
	}
	bare := stringLitRe.ReplaceAllString(string(srccomment.Strip(filePath, []byte(src))), `""`)
	if !regexp.MustCompile(`\b` + regexp.QuoteMeta(last) + `\b`).MatchString(bare) {
		return name, false
	}
	g.precisionResolve(filePath, OutcomeDropped, CodeChMessageType, "channel "+name, "a message type used in this file (never written as a name in quotes), not a channel name")
	return name, true
}
