package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// history gives a project versions, oldest first, each with documents a
// summary must not need, and returns their ids.
func history(t *testing.T, db *Store, project Project, verdicts ...string) []string {
	t.Helper()
	heavy := strings.Repeat("x", 4096)
	ids := make([]string, 0, len(verdicts))
	for index, verdict := range verdicts {
		options := `{"edited":false}`
		if index == 1 {
			options = `{"edited":true}`
		}
		generation, err := db.AddGeneration(context.Background(), Generation{ProjectID: project.ID, Iteration: index + 1, Engine: "rules", Model: fmt.Sprintf("model-%d", index),
			IRJSON: `{"heavy":"` + heavy + `"}`, ComposeYAML: heavy, DeployMD: heavy, FactsJSON: heavy, OptionsJSON: options, ValidationJSON: verdict}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, generation.ID)
	}
	return ids
}

// TestGenerationSummariesReadWhatAHistoryShows: a summary carries a
// version's number, engine, whether it was edited by hand and how its
// test went, as the whole version says them; pages hold their share,
// newest first, with the total.
func TestGenerationSummariesReadWhatAHistoryShows(t *testing.T) {
	ctx := context.Background()
	db, _, _ := openTestStore(t)
	project := saveProject(t, db, "alpha")
	other := saveProject(t, db, "beta")
	passed, failed := `{"result":"PASS","iteration":1}`, `{"result":"FAIL","reason":"unhealthy","detail":"app is unhealthy"}`
	ids := history(t, db, project, "", passed, failed, "not json", `{"result":""}`)
	history(t, db, other, passed)
	summaries, total, err := db.GenerationSummaries(ctx, project.ID, HistoryPage, 0)
	if err != nil || total != 5 || len(summaries) != 5 {
		t.Fatalf("%d of %d summaries: %v", len(summaries), total, err)
	}
	whole, err := db.Generations(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for index, summary := range summaries {
		generation := whole[index]
		if summary.ID != generation.ID || summary.Number != generation.Number || summary.Iteration != generation.Iteration ||
			summary.Engine != generation.Engine || summary.Model != generation.Model || !summary.CreatedAt.Equal(generation.CreatedAt) {
			t.Fatalf("summary %d differs from its version: %+v", index, summary)
		}
	}
	newest, edited, firstFailed := summaries[0], summaries[3], summaries[2]
	if newest.Tested() || summaries[1].Tested() || summaries[4].Tested() {
		t.Fatalf("a version never tested, or with an unreadable verdict, reads as tested: %+v", summaries)
	}
	if !edited.Edited || !edited.Passed() || edited.ID != ids[1] || summaries[0].Edited {
		t.Fatalf("the edited, passed version: %+v", edited)
	}
	if !firstFailed.Tested() || firstFailed.Passed() || firstFailed.Reason != "unhealthy" || firstFailed.Detail != "app is unhealthy" {
		t.Fatalf("the failed version: %+v", firstFailed)
	}
	page, total, err := db.GenerationSummaries(ctx, project.ID, 2, 2)
	if err != nil || total != 5 || len(page) != 2 || page[0].ID != summaries[2].ID || page[1].ID != summaries[3].ID {
		t.Fatalf("the second page of two: %+v of %d, %v", page, total, err)
	}
	if beyond, total, err := db.GenerationSummaries(ctx, project.ID, 2, 10); err != nil || total != 5 || len(beyond) != 0 {
		t.Fatalf("a page past the end: %+v, %v", beyond, err)
	}
	if none, total, err := db.GenerationSummaries(ctx, "no-such-project", HistoryPage, 0); err != nil || total != 0 || len(none) != 0 {
		t.Fatalf("a project with no versions: %+v %d %v", none, total, err)
	}
}

// TestTestedGenerationAndPassedVerdicts: the newest tested version, or a
// tested one by its id, comes back whole and alone; passed verdicts come
// newest first and no further than asked.
func TestTestedGenerationAndPassedVerdicts(t *testing.T) {
	ctx := context.Background()
	db, _, _ := openTestStore(t)
	project := saveProject(t, db, "alpha")
	first, second, failed := `{"result":"PASS","detail":"first"}`, `{"result":"PASS","detail":"second"}`, `{"result":"FAIL","detail":"third"}`
	ids := history(t, db, project, first, "", second, failed, "")
	newest, found, err := db.TestedGeneration(ctx, project.ID, "")
	if err != nil || !found || newest.ID != ids[3] || newest.ValidationJSON != failed || newest.ComposeYAML == "" {
		t.Fatalf("the newest tested version: %s %v %v", newest.ID, found, err)
	}
	named, found, err := db.TestedGeneration(ctx, project.ID, ids[0])
	if err != nil || !found || named.ID != ids[0] || named.ValidationJSON != first {
		t.Fatalf("a tested version by id: %s %v %v", named.ID, found, err)
	}
	for name, id := range map[string]string{"an untested version": ids[1], "another project's": "nope"} {
		if _, found, err := db.TestedGeneration(ctx, project.ID, id); err != nil || found {
			t.Fatalf("%s was found as tested: %v", name, err)
		}
	}
	if _, found, err := db.TestedGeneration(ctx, saveProject(t, db, "beta").ID, ""); err != nil || found {
		t.Fatalf("a project never tested: %v", err)
	}
	var seen []string
	if err := db.PassedVerdicts(ctx, project.ID, func(verdict string) bool {
		seen = append(seen, verdict)
		return true
	}); err != nil || len(seen) != 2 || seen[0] != second || seen[1] != first {
		t.Fatalf("passed verdicts, newest first: %v %v", seen, err)
	}
	visits := 0
	if err := db.PassedVerdicts(ctx, project.ID, func(string) bool {
		visits++
		return false
	}); err != nil || visits != 1 {
		t.Fatalf("reading went on after the visit said stop: %d visits, %v", visits, err)
	}
}
