package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/alexdx2/chronicle-core/graph/viewmodel"
	"github.com/alexdx2/chronicle-core/store"
	"github.com/spf13/cobra"
)

// newViewCmd renders a diagram preset from the local graph without an agent
// or a dashboard — the same View the MCP tool and the dashboard draw, as
// text, mermaid or JSON. It exists so a script (scripts/diagram-smoke.sh)
// can look at what a reader would get on any repository.
func newViewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "view",
		Short: "Render diagram presets from the graph (text, mermaid, JSON)",
	}
	render := &cobra.Command{
		Use:   "render",
		Short: "Render one preset: --preset c1|c2|c3|deps|impact|path|flow|data|api|services|flows",
		Run: func(cmd *cobra.Command, args []string) {
			g := openGraph()
			defer g.Store().Close()
			preset, _ := cmd.Flags().GetString("preset")
			target, _ := cmd.Flags().GetString("target")
			domain, _ := cmd.Flags().GetString("domain")
			format, _ := cmd.Flags().GetString("format")
			if !viewmodel.IsPreset(preset) {
				outputError(fmt.Errorf("unknown preset %q (want one of %s)", preset, strings.Join(viewmodel.Presets, "|")))
			}
			if domain == "" {
				domain = largestDomainOf(g.Store())
			}
			v, err := viewmodel.BuildPreset(g.Store(), preset, domain, target)
			if err != nil {
				outputError(err)
			}
			switch format {
			case "text":
				fmt.Fprint(os.Stdout, viewmodel.RenderText(v))
			case "mermaid":
				if m := viewmodel.RenderMermaid(v); m != "" {
					fmt.Fprint(os.Stdout, m)
				} else {
					fmt.Fprint(os.Stdout, viewmodel.RenderMarkdown(v))
				}
			case "json":
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(v); err != nil {
					outputError(err)
				}
			case "summary":
				outputJSON(viewSummary(v, preset, domain, target))
			default:
				outputError(fmt.Errorf("unknown format %q (want text|mermaid|json|summary)", format))
			}
		},
	}
	render.Flags().String("preset", "c2", "Preset to render")
	render.Flags().String("target", "", "Subject for c3 (service), deps/impact/flow (node key), path (\"A,B\")")
	render.Flags().String("domain", "", "Domain key (default: the domain with most active nodes)")
	render.Flags().String("format", "text", "text|mermaid|json|summary")
	cmd.AddCommand(render)
	return cmd
}

// largestDomainOf is the domain with most active nodes — what the MCP tool
// also defaults to.
func largestDomainOf(st *store.Store) string {
	nodes, err := st.ListNodes(store.NodeFilter{})
	if err != nil {
		return ""
	}
	counts := map[string]int{}
	for _, n := range nodes {
		if n.Status == "active" && n.DomainKey != "" {
			counts[n.DomainKey]++
		}
	}
	best, bestN := "", -1
	for d, c := range counts {
		if c > bestN || (c == bestN && d < best) {
			best, bestN = d, c
		}
	}
	return best
}

// viewSummary is the machine-readable digest the diagram gate reads. quality
// is counted on the graph edges before folding and budget; arrows and
// arrow_signals count only arrows drawn between two non-hidden endpoints, and
// signals/arrow_signals are display facts that gate nothing.
func viewSummary(v *viewmodel.View, preset, domain, target string) map[string]any {
	drawn, free, signals := 0, 0, 0
	hiddenKey := map[string]bool{}
	for _, n := range v.Nodes {
		if n.RenderMode == "hidden" {
			hiddenKey[n.Key] = true
			continue
		}
		drawn++
		if n.Group == "" {
			free++
		}
		if n.Signal != "" {
			signals++
		}
	}
	hidden := 0
	for _, h := range v.Hidden {
		hidden += h.Count
	}
	arrows, arrowSignals := 0, 0
	for _, e := range v.Edges {
		if hiddenKey[e.From] || hiddenKey[e.To] {
			continue
		}
		arrows++
		if e.Signal != "" {
			arrowSignals++
		}
	}
	return map[string]any{
		"preset": preset, "domain": domain, "target": target,
		"frames": len(v.Groups), "cards": drawn, "free": free, "arrows": arrows,
		"hidden": hidden, "signals": signals, "arrow_signals": arrowSignals,
		"quality": v.Quality, "notes": v.Notes, "budget": viewmodel.PresetBudget(preset),
	}
}
