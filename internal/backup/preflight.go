package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aiulian25/composewright/internal/composefile"
	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/pipeline"
	"github.com/aiulian25/composewright/internal/policy"
	"github.com/aiulian25/composewright/internal/rules"
	"github.com/aiulian25/composewright/internal/store"
)

// Preflight checks the complete archive against this install before any key,
// settings file or project is written. Legacy format-one archives stay valid
// when their plans match the supported schema; unknown shapes are refused.
func Preflight(archive Archive, configuration config.Config) error {
	if archive.Snapshot != "" && archive.Snapshot != snapshotFormat {
		return fmt.Errorf("backup snapshot format is not supported")
	}
	if err := archive.problem(); err != nil {
		return err
	}
	if err := archive.Settings.Apply(configuration).Validate(); err != nil {
		return fmt.Errorf("backup settings do not fit this install: %w", err)
	}
	if len(rules.LoadCatalogue(archive.Catalogue).Problems) > 0 {
		return fmt.Errorf("backup catalogue cannot be loaded")
	}
	for _, record := range archive.Projects {
		if err := store.ValidateProjectOrganization(record.Project); err != nil {
			return fmt.Errorf("project %s has invalid organization metadata: %w", record.Project.Name, err)
		}
		if len(record.Generations) == 0 {
			return fmt.Errorf("project %s has no generations", record.Project.Name)
		}
		numbers := map[int]bool{}
		variables := map[string]bool{}
		for _, variable := range record.Variables {
			if variables[variable.Key] {
				return fmt.Errorf("project %s has duplicate variables", record.Project.Name)
			}
			variables[variable.Key] = true
		}
		for _, kept := range record.Generations {
			g := kept.Generation
			if g.Number < 1 || numbers[g.Number] {
				return fmt.Errorf("project %s has invalid version numbers", record.Project.Name)
			}
			numbers[g.Number] = true
			plan, err := ir.Decode([]byte(g.IRJSON))
			if err != nil {
				return fmt.Errorf("project %s version %d has an incompatible plan", record.Project.Name, g.Number)
			}
			if err = ir.ValidateSchema(plan); err != nil {
				return fmt.Errorf("project %s version %d has an incompatible plan", record.Project.Name, g.Number)
			}
			if _, err := composefile.Load(context.Background(), "compose.yaml", []byte(g.ComposeYAML), nil, false); err != nil {
				return fmt.Errorf("project %s version %d has invalid Compose YAML", record.Project.Name, g.Number)
			}
			var options pipeline.Options
			if err = json.Unmarshal([]byte(g.OptionsJSON), &options); err != nil {
				return fmt.Errorf("project %s has incompatible options", record.Project.Name)
			}
			var report policy.Report
			if err = json.Unmarshal([]byte(g.PolicyJSON), &report); err != nil {
				return fmt.Errorf("project %s has incompatible policy data", record.Project.Name)
			}
			if err = bundledFilesProblem(plan, g.Files); err != nil {
				return fmt.Errorf("project %s %w", record.Project.Name, err)
			}
		}
	}
	return nil
}

// bundledFilesProblem says what is wrong with the files a plan bundles: each
// is declared once, kept directly under config/, mounted in a service of
// the plan and present, and no file comes undeclared.
func bundledFilesProblem(plan *ir.IR, files map[string][]byte) error {
	declared := map[string]bool{}
	for _, file := range plan.ConfigFiles {
		_, planned := plan.Service(file.Service)
		if !ir.IsConfigPath(file.Path) || declared[file.Path] || !planned {
			return errors.New("has an unsafe bundled path")
		}
		declared[file.Path] = true
		if _, found := files[file.Path]; !found {
			return errors.New("is missing a bundled file")
		}
	}
	for name := range files {
		if !declared[name] {
			return errors.New("has an unsafe bundled path")
		}
	}
	return nil
}
