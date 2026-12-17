package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexdx2/chronicle-core/telemetry"
	"github.com/spf13/cobra"
)

func newTelemetryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "telemetry",
		Short: "Inspect Chronicle usage, accuracy, and session effectiveness telemetry",
	}
	cmd.AddCommand(newTelemetryReportCmd(), newTelemetryPathCmd(), newTelemetryFeedbackCmd())
	return cmd
}

func newTelemetryPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the local telemetry JSONL file path",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(telemetry.DefaultPath())
		},
	}
}

func newTelemetryReportCmd() *cobra.Command {
	var days int
	var projectFilter string
	var jsonOut bool
	var noTranscripts bool
	var filePath string

	cmd := &cobra.Command{
		Use:   "report",
		Short: "Summarize live MCP telemetry and local LLM session adoption/fallback",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			rep, err := telemetry.BuildReport(telemetry.ReportOptions{
				FilePath:           filePath,
				Days:               days,
				ProjectFilter:      projectFilter,
				IncludeTranscripts: !noTranscripts,
			})
			if err != nil {
				return err
			}
			if jsonOut {
				outputJSON(rep)
				return nil
			}
			fmt.Print(telemetry.FormatReport(rep))
			return nil
		},
	}
	cmd.Flags().IntVar(&days, "days", 30, "Lookback window in days")
	cmd.Flags().StringVar(&projectFilter, "project", "", "Substring filter matched against cwd/repo/project name")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit full report as JSON")
	cmd.Flags().BoolVar(&noTranscripts, "no-transcripts", false, "Skip scanning local Claude Code / Codex session transcripts")
	cmd.Flags().StringVar(&filePath, "file", "", "Override telemetry JSONL file path")
	return cmd
}

func newTelemetryFeedbackCmd() *cobra.Command {
	var verdict, tool, nodeKey, note, eventID string

	cmd := &cobra.Command{
		Use:   "feedback",
		Short: "Record manual accuracy or usefulness feedback for Chronicle",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			v := strings.ToLower(strings.TrimSpace(verdict))
			if !telemetry.ValidVerdicts[v] {
				return fmt.Errorf("invalid --verdict %q: want one of accurate, inaccurate, incomplete, stale, useful, not_useful", verdict)
			}
			cwd := projectPath
			if cwd == "" {
				cwd, _ = os.Getwd()
			}
			if abs, err := filepath.Abs(cwd); err == nil {
				cwd = abs
			}
			rec := telemetry.Default()
			id := ""
			if rec != nil {
				id = rec.Record(telemetry.Event{
					Kind:          telemetry.KindFeedback,
					Client:        "cli",
					Server:        "chronicle",
					CWD:           cwd,
					TargetEventID: eventID,
					TargetTool:    tool,
					NodeKey:       nodeKey,
					Verdict:       v,
					Note:          note,
				})
			}
			outputJSON(map[string]any{
				"recorded": rec != nil && id != "",
				"event_id": id,
				"verdict":  v,
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&verdict, "verdict", "", "accurate | inaccurate | incomplete | stale | useful | not_useful (required)")
	cmd.Flags().StringVar(&tool, "tool", "", "MCP tool name being rated")
	cmd.Flags().StringVar(&nodeKey, "node-key", "", "Related node_key")
	cmd.Flags().StringVar(&note, "note", "", "Explanation or missing detail")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Related telemetry event_id")
	_ = cmd.MarkFlagRequired("verdict")
	return cmd
}
