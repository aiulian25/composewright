package pipeline

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/rules"
)

const (
	deploymentChoiceMessage = "the repository holds %d deployments the rules cannot choose between: %s; name one with --compose-file"
	deploymentChoiceNote    = "several deployments found; one has to be chosen"
	appDirectoryProblem     = "app directory %q is not a folder of the repository"
)

// DeploymentChoice stops a generation that was asked to check first, before
// any image is inspected or model asked, because the repository ships
// several deployments and none stands out. Discovery lists them.
type DeploymentChoice struct {
	Discovery rules.Discovery
}

func (choice *DeploymentChoice) Error() string {
	var paths []string
	for _, deployment := range choice.Discovery.Deployments {
		if deployment.Automatic {
			paths = append(paths, deployment.Path)
		}
	}
	return fmt.Sprintf(deploymentChoiceMessage, len(paths), strings.Join(paths, ", "))
}

// askDeployment returns the choice a person has to make when options ask
// for one and input names no compose file, neither now nor from the
// project's last generation.
func askDeployment(options *Options, input rules.Input) error {
	if !options.AskDeployment || input.ComposeFile != "" {
		return nil
	}
	discovery := rules.Discover(input)
	if !discovery.Ambiguous {
		return nil
	}
	return &DeploymentChoice{Discovery: discovery}
}

// scopeToApp reads a whole repository from the app directory a person
// chose, as a link to that folder would: sibling apps add nothing to the
// facts. A source that already selects a folder keeps it.
func scopeToApp(source *fetch.Source, directory string) error {
	if directory == "" || source.Subdir != "" {
		return nil
	}
	if !fetch.SafeRepositoryPath(directory, false) {
		return fmt.Errorf(appDirectoryProblem, directory)
	}
	root, err := os.OpenRoot(source.Directory)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(directory)
	if err != nil || !info.IsDir() {
		return errors.Join(fmt.Errorf(appDirectoryProblem, directory), err)
	}
	source.Subdir = directory
	return nil
}
