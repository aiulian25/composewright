package web

import (
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/rules"
)

const (
	pageDeployment        = "deployment"
	deploymentTitle       = "Which deployment?"
	fieldDeployment       = "deployment"
	fieldCustomDeployment = "custom"
	noDeploymentChoice    = "This run has no deployment to choose."
	deploymentUnchosen    = "Choose a deployment, or give the path of a compose file in the repository."
	deploymentPathProblem = "A compose file path stays inside the repository: no leading /, no .. and no empty parts."
	servicesJoiner        = ", "
)

// deploymentChoice is a generation that stopped to ask which deployment is
// meant: what was found, and the request to start again with the answer.
type deploymentChoice struct {
	discovery rules.Discovery
	ask       generationRequest
}

// deploymentOption is one deployment on the page.
type deploymentOption struct {
	Path      string
	App       string
	Services  string
	Signals   []string
	Reasons   []string
	Questions []string
	Selected  bool
}

type deploymentView struct {
	Job     string
	Source  string
	Problem string
	Custom  string
	// Startable are the deployments the rules would start from; Variants
	// the ones they leave aside, which can still be chosen.
	Startable []deploymentOption
	Variants  []deploymentOption
}

func deploymentURL(job string) string {
	return "/jobs/" + job + "/" + pageDeployment
}

func deploymentOptions(discovery rules.Discovery, automatic bool, selected string) []deploymentOption {
	var options []deploymentOption
	for _, found := range discovery.Deployments {
		if found.Automatic != automatic {
			continue
		}
		options = append(options, deploymentOption{Path: found.Path, App: found.Directory, Services: strings.Join(found.Services, servicesJoiner),
			Signals: found.Signals, Reasons: found.Reasons, Questions: found.Questions, Selected: found.Path == selected})
	}
	return options
}

// deploymentPage asks which of the deployments a run found is meant.
func (server *Server) deploymentPage(writer http.ResponseWriter, request *http.Request, current *visit) error {
	running, err := server.job(request)
	if err != nil {
		return err
	}
	choice := running.snapshot().Choice
	if choice == nil {
		return badRequest(noDeploymentChoice)
	}
	return server.renderDeployment(writer, request, current, running.ID, choice, deploymentView{}, http.StatusOK)
}

func (server *Server) renderDeployment(writer http.ResponseWriter, request *http.Request, current *visit, job string, choice *deploymentChoice, view deploymentView, status int) error {
	selected := request.PostFormValue(fieldDeployment)
	view.Job, view.Source = job, strings.TrimPrefix(choice.ask.source, httpsPrefix)
	view.Startable, view.Variants = deploymentOptions(choice.discovery, true, selected), deploymentOptions(choice.discovery, false, selected)
	page := server.page(request, current, deploymentTitle).flow(stepAnalyse)
	page.Data = view
	return server.render(writer, status, pageDeployment, page)
}

// chooseDeployment starts the generation again from the deployment chosen:
// one of those found, read from its app's folder, or a compose file named
// by its path.
func (server *Server) chooseDeployment(writer http.ResponseWriter, request *http.Request, current *visit) error {
	running, err := server.job(request)
	if err != nil {
		return err
	}
	choice := running.snapshot().Choice
	if choice == nil {
		return badRequest(noDeploymentChoice)
	}
	ask := choice.ask
	custom := field(request, fieldCustomDeployment)
	found, listed := choice.discovery.Deployment(request.PostFormValue(fieldDeployment))
	problem := ""
	switch {
	case custom != "" && !fetch.SafeRepositoryPath(filepath.ToSlash(custom), false):
		problem = deploymentPathProblem
	case custom != "":
		ask.composeFile = path.Clean(filepath.ToSlash(custom))
	case listed:
		ask.composeFile, ask.appDirectory = found.Path, found.Scope
	default:
		problem = deploymentUnchosen
	}
	if problem == "" {
		err = server.launch(writer, request, current, ask)
		if err == nil {
			return nil
		}
		_, problem = intakeFailure(err)
	}
	return server.renderDeployment(writer, request, current, running.ID, choice, deploymentView{Problem: problem, Custom: custom}, http.StatusBadRequest)
}
