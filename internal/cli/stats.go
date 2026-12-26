package cli

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/aiulian25/composewright/internal/pipeline"
)

const millisecondsUnit = " ms"

func (application *app) statsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Show how long runs and their stages take",
		Long: `Show, for generations, revisions and test runs, the median, the 95th
percentile and the longest time of the whole run and of each stage, over the
newest runs kept. Each run leaves a compact summary of its stage times and of
the requests, cache hits and model tokens it took; it holds no file content,
variable or secret.`,
		Example: "  composewright stats\n  composewright stats --json",
		Args:    cobra.NoArgs,
		RunE:    func(command *cobra.Command, _ []string) error { return application.runStats(command.Context()) },
	}
}

func (application *app) runStats(ctx context.Context) error {
	workspace, err := application.openWorkspace(ctx)
	if err != nil {
		return err
	}
	defer workspace.Close()
	stats, err := pipeline.Stats(ctx, workspace.Store)
	if err != nil {
		return err
	}
	if application.global.json {
		return writeJSON(application.stdout, stats)
	}
	if len(stats) == 0 {
		fmt.Fprintln(application.stdout, "No runs measured yet.")
		return nil
	}
	rows := [][]string{{"RUN", "STAGE", "RUNS", "P50", "P95", "LONGEST"}}
	for _, stage := range stats {
		rows = append(rows, []string{stage.Kind, stage.Stage, strconv.Itoa(stage.Runs), milliseconds(stage.P50MS), milliseconds(stage.P95MS), milliseconds(stage.MaxMS)})
	}
	return table(application.stdout, rows...)
}

func milliseconds(value int64) string {
	return strconv.FormatInt(value, 10) + millisecondsUnit
}
