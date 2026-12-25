package review

import (
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/alexdx2/chronicle-core/internal/lexicon"
)

// MarkdownOptions configures RenderMarkdown.
type MarkdownOptions struct {
	// FileURL is the address of a file of the repository without its revision,
	// "https://host/group/repo/-/blob/": names become links to their line.
	FileURL string
	// Plain leaves out what a caller that escapes HTML would break: the folded
	// full list behind an "and N more".
	Plain bool
}

// FileURLFromEnv is the file address of the repository a CI job runs for: the
// variables GitLab and GitHub set in every job. "" outside CI.
func FileURLFromEnv(getenv func(string) string) string {
	if u := getenv("CI_PROJECT_URL"); u != "" {
		return strings.TrimRight(u, "/") + "/-/blob/"
	}
	if s, r := getenv("GITHUB_SERVER_URL"), getenv("GITHUB_REPOSITORY"); s != "" && r != "" {
		return strings.TrimRight(s, "/") + "/" + r + "/blob/"
	}
	return ""
}

const (
	commentTitle = "### Chronicle review"
	maxNames     = 8 // names in one line, the rest is counted
	maxUsers     = 3 // places named for one user repository group
	maxBehind    = 3 // endpoints told one by one when the code behind them changed
)

// RenderMarkdown is the merge request comment: what the change does at the
// borders of the code, and who uses what it takes away. It has nothing the
// diff itself shows better: no list of files, no imports, no evidence. The
// JSON report holds everything (RenderJSON).
func RenderMarkdown(r *ReviewResult, o MarkdownOptions) (string, error) {
	w := &comment{r: r, o: o}
	w.line(commentTitle)
	w.line("")
	switch {
	case r.Base.Origin == OriginMissing || r.Head.Origin == OriginMissing:
		w.line(missingText(r))
	case r.SameCommit():
		w.line(fmt.Sprintf("Nothing to compare: base and head are the same commit (%s).", code(shortSHA(r.Head.Commit))))
	default:
		w.points()
	}
	return strings.TrimRight(w.b.String(), "\n") + "\n", nil
}

// SameCommit: the range is empty, so a result without findings says nothing.
func (r *ReviewResult) SameCommit() bool {
	return r.Head.Commit != "" && r.Base.Commit == r.Head.Commit && len(r.ChangedFiles) == 0
}

func missingText(r *ReviewResult) string {
	if len(r.Warnings) > 0 {
		return plainText(r.Warnings[0]) + "."
	}
	return headMissingGraphMessage + "."
}

type comment struct {
	r *ReviewResult
	o MarkdownOptions
	b strings.Builder
	// cut are the full lists of the lines that say "and N more".
	cut []string
}

func (w *comment) line(s string) { w.b.WriteString(s + "\n") }

func (w *comment) points() {
	check, rest := splitChecks(w.r.Points)
	if len(check) > 0 {
		w.line("**Check before merging**")
		w.line("")
		for _, l := range w.checkLines(check) {
			w.line("- " + l)
		}
		w.line("")
	}
	lines := w.changeLines(rest)
	switch {
	case len(lines) > 0:
		if len(check) > 0 {
			w.line("**What else changes**")
			w.line("")
		}
		for _, l := range lines {
			w.line("- " + l)
		}
		w.line("")
	case len(check) == 0:
		w.line(nothingText(w.r))
		w.line("")
	}
	if len(w.cut) > 0 && !w.o.Plain {
		w.line("<details><summary>Full list</summary>")
		w.line("")
		for _, l := range w.cut {
			w.line("- " + l)
		}
		w.line("")
		w.line("</details>")
		w.line("")
	}
	for _, l := range w.limits() {
		w.line(l)
		w.line("")
	}
}

func nothingText(r *ReviewResult) string {
	s := "No endpoint, event, stored field or call between services changes"
	if len(unreadFiles(r)) > 0 {
		s += " in the files that were read"
	}
	return s + "."
}

// splitChecks separates what can break somebody from what is only new or gone.
func splitChecks(ps []Point) (check, rest []Point) {
	for _, p := range ps {
		if p.Breaks() || p.Action == ActionBehind {
			check = append(check, p)
		} else {
			rest = append(rest, p)
		}
	}
	sort.SliceStable(check, func(i, j int) bool { return check[i].Breaks() && !check[j].Breaks() })
	return check, rest
}

func (w *comment) checkLines(ps []Point) []string {
	var out []string
	var behind []Point
	for _, p := range ps {
		if p.Action == ActionBehind {
			behind = append(behind, p)
			continue
		}
		out = append(out, w.name(p)+" "+goneText(p.Kind)+": "+w.users(p.Users)+".")
	}
	if len(behind) <= maxBehind {
		for _, p := range behind {
			where := ""
			if p.Via != "" {
				where = " (" + w.place(Place{File: p.Via}, true) + ")"
			}
			out = append(out, "The code behind "+w.name(p)+" changes"+where+", used by "+w.users(p.Users)+".")
		}
		return out
	}
	owners := map[string]bool{}
	for _, p := range behind {
		for _, u := range p.Users {
			owners[u.owner()] = true
		}
	}
	return append(out, fmt.Sprintf("The code behind %d endpoints and events used by %s changes: %s.",
		len(behind), codeList(sortedKeys(owners)), w.names("Changed code behind", behind)))
}

func goneText(k PointKind) string {
	switch k {
	case PointPublish:
		return "is no longer published but still read"
	case PointConsume:
		return "is no longer read but still published"
	case PointExport:
		return "is gone but still imported"
	}
	return "is removed but still used"
}

// owner names who a place belongs to: another repository, another service of
// this one, or "" for the code under review.
func (p Place) owner() string {
	if p.Repo != "" {
		return p.Repo
	}
	return p.Service
}

// users lists the places by repository: "billing (`a.ts:82`), orders (`b.ts:3`)".
func (w *comment) users(us []Place) string {
	by := map[string][]Place{}
	var order []string
	for _, u := range us {
		k := u.owner()
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], u)
	}
	var out []string
	for _, k := range order {
		var at []string
		for _, u := range by[k] {
			if u.File != "" {
				at = append(at, w.place(u, true))
			}
		}
		if n := len(at); n > maxUsers {
			at = append(at[:maxUsers], fmt.Sprintf("%d more", n-maxUsers))
		}
		switch places := strings.Join(at, ", "); {
		case k == "":
			out = append(out, places)
		case places == "":
			out = append(out, code(k))
		default:
			out = append(out, code(k)+" ("+places+")")
		}
	}
	return strings.Join(out, ", ")
}

// changeLines is one line per kind of change.
func (w *comment) changeLines(ps []Point) []string {
	type group struct {
		title string
		ps    []Point
	}
	var groups []*group
	at := map[string]*group{}
	for _, p := range ps {
		t := changeTitle(p)
		g := at[t]
		if g == nil {
			g = &group{title: t}
			at[t] = g
			groups = append(groups, g)
		}
		g.ps = append(g.ps, p)
	}
	var out []string
	for _, g := range groups {
		title := g.title
		if len(g.ps) == 1 {
			title = singular(title)
		}
		if g.ps[0].Kind == PointCall && g.ps[0].Name == "" { // known by the service's name only
			var places []string
			for _, p := range g.ps {
				places = append(places, w.place(p.At, p.Action != ActionRemoved))
			}
			out = append(out, title+": "+strings.Join(places, ", "))
			continue
		}
		out = append(out, title+": "+w.names(title, g.ps))
	}
	return out
}

// changeTitle is the plural heading of a point's line.
func changeTitle(p Point) string {
	added := p.Action == ActionAdded
	pick := func(a, b string) string {
		if added {
			return a
		}
		return b
	}
	switch p.Kind {
	case PointEndpoint:
		return pick("New endpoints", "Removed endpoints")
	case PointCall:
		switch {
		case p.Repo == "":
			return pick("New calls, receiver not known", "Dropped calls")
		case p.Guess:
			return pick("New calls, probably to ", "Dropped calls, probably to ") + code(p.Repo)
		}
		return pick("New calls to ", "Dropped calls to ") + code(p.Repo)
	case PointSystem:
		return pick("New outside systems", "No longer used outside systems")
	case PointPublish:
		return pick("New published events", "Events no longer published")
	case PointConsume:
		return pick("New consumed events", "Events no longer consumed")
	case PointModel:
		return pick("New models", "Removed models")
	case PointField:
		if p.Action == ActionChanged {
			return "Changed fields"
		}
		return pick("New fields", "Removed fields")
	}
	return pick("New exports", "Removed exports")
}

func singular(title string) string {
	for _, r := range [][2]string{{"endpoints", "endpoint"}, {"calls", "call"}, {"systems", "system"}, {"events", "event"}, {"Events", "Event"}, {"models", "model"}, {"fields", "field"}, {"exports", "export"}} {
		if s := strings.Replace(title, r[0], r[1], 1); s != title {
			return s
		}
	}
	return title
}

// names lists at most maxNames of the points and keeps the full list aside.
func (w *comment) names(title string, ps []Point) string {
	var all []string
	for _, p := range ps {
		all = append(all, w.name(p)+w.detail(p, len(ps)))
	}
	if len(all) <= maxNames+1 { // "and 1 more" is as long as the name
		return strings.Join(all, ", ")
	}
	w.cut = append(w.cut, title+": "+strings.Join(all, ", "))
	return strings.Join(all[:maxNames], ", ") + fmt.Sprintf(" and %d more", len(all)-maxNames)
}

// name is the point's name, linked to its line when the files have an address.
func (w *comment) name(p Point) string {
	return w.link(code(p.Name), p.At, p.Action != ActionRemoved)
}

// detail is what one name needs besides itself, of n in its line.
func (w *comment) detail(p Point, n int) string {
	var parts []string
	switch p.Kind {
	case PointModel:
		if p.Count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.Count, pluralize(p.Count, "field", "fields")))
		}
	case PointField:
		if p.Action == ActionChanged {
			parts = append(parts, code(p.Was)+" to "+code(p.Now))
		}
	case PointExport:
		parts = append(parts, code(p.Repo))
	case PointCall:
		if p.Host != "" && p.Repo == "" {
			parts = append(parts, "at "+code(p.Host))
		}
	case PointPublish, PointConsume:
		owners := map[string]bool{}
		for _, u := range p.Users {
			if o := u.owner(); o != "" {
				owners[o] = true
			}
		}
		if len(owners) > 0 {
			word := "read by "
			if p.Kind == PointConsume {
				word = "from "
			}
			parts = append(parts, word+codeList(sortedKeys(owners)))
		}
	}
	// Without links a short line still says where.
	if w.o.FileURL == "" && n <= maxUsers && p.At.File != "" {
		parts = append(parts, w.place(p.At, p.Action != ActionRemoved))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// place names a line of code: a link when it has an address, else its path.
func (w *comment) place(p Place, atHead bool) string {
	label := p.File
	linked := w.o.FileURL != "" && p.Repo == ""
	if linked { // the link holds the full path
		label = path.Join(path.Base(path.Dir(p.File)), path.Base(p.File))
	}
	if p.Line > 0 {
		label = fmt.Sprintf("%s:%d", label, p.Line)
	}
	return w.link(code(label), p, atHead)
}

func (w *comment) link(text string, p Place, atHead bool) string {
	rev := w.r.Head.Commit
	if !atHead {
		rev = w.r.Base.Commit
	}
	if w.o.FileURL == "" || p.Repo != "" || p.File == "" || rev == "" {
		return text
	}
	segs := strings.Split(p.File, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	u := w.o.FileURL + rev + "/" + strings.Join(segs, "/")
	if p.Line > 0 {
		u += fmt.Sprintf("#L%d", p.Line)
	}
	return "[" + text + "](" + u + ")"
}

// limits says what the review could not see, when that can hide a finding.
func (w *comment) limits() []string {
	var out []string
	if files := unreadFiles(w.r); len(files) > 0 {
		out = append(out, fmt.Sprintf("_%d of %d changed files not read, a change in them is not listed: %s._",
			len(files), len(w.r.ChangedFiles), codeListMax(files, maxUsers)))
	}
	if len(w.r.Unseen) > 0 {
		out = append(out, "_Not checked for users: "+codeListMax(w.r.Unseen, maxNames)+" (no readable graph)._")
	}
	if w.r.CrossingsError != "" {
		out = append(out, "_The calls between repositories could not be read, so a user of a removed endpoint may be missing._")
	}
	return out
}

// unreadFiles are the changed source files no reading of the head covers. A
// test or a style sheet states no endpoint, event or field, so an unread one
// hides nothing.
func unreadFiles(r *ReviewResult) []string {
	seen := map[string]bool{}
	for _, f := range r.Findings {
		if f.Severity == SeverityUnknown && f.Reason != ReasonBaseStaleFile && f.Reason != ReasonModelCoverageUnknown && f.File != "" &&
			!isTestPath(f.File) && !lexicon.Default().StyleFile(f.File) {
			seen[f.File] = true
		}
	}
	return sortedKeys(seen)
}

func codeList(names []string) string { return codeListMax(names, maxNames) }

func codeListMax(names []string, limit int) string {
	var out []string
	for _, n := range names {
		out = append(out, code(n))
	}
	if len(out) > limit+1 {
		return strings.Join(out[:limit], ", ") + fmt.Sprintf(" and %d more", len(out)-limit)
	}
	return strings.Join(out, ", ")
}

// code makes graph-derived text a code span: one line, nothing in it can close
// the span.
func code(s string) string {
	return "`" + strings.ReplaceAll(plainLine(s), "`", "'") + "`"
}

// plainText is untrusted text outside a code span.
func plainText(s string) string {
	return strings.NewReplacer("<", "&lt;", "`", "'", "[", "\\[", "*", "\\*", "_", "\\_").Replace(plainLine(s))
}

func plainLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func pluralize(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
