package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/aiulian25/composewright/internal/fetch"
)

const (
	pageReadings       = "readings"
	referenceTitle     = "Which branch or tag?"
	fieldReference     = "reference"
	noReferenceChoice  = "This run has no branch or tag to choose."
	referenceUnchosen  = "Choose one of the readings of the link."
	wholeRepository    = "the whole repository"
	referenceFolderSub = "folder %s"
)

// linkReadings is a generation that stopped because its link can be
// read in more than one way: the readings, and the request to start again
// with the one chosen.
type linkReadings struct {
	choices []fetch.RefChoice
	ask     generationRequest
}

type readingsView struct {
	Job     string
	Source  string
	Problem string
	Choices []option
}

func readingsURL(job string) string {
	return "/jobs/" + job + "/" + pageReadings
}

// readingsPage asks which reading of an ambiguous link is meant.
func (server *Server) readingsPage(writer http.ResponseWriter, request *http.Request, current *visit) error {
	running, err := server.job(request)
	if err != nil {
		return err
	}
	choice := running.snapshot().Readings
	if choice == nil {
		return badRequest(noReferenceChoice)
	}
	return server.renderReadings(writer, request, current, running.ID, choice, "", http.StatusOK)
}

func (server *Server) renderReadings(writer http.ResponseWriter, request *http.Request, current *visit, job string, choice *linkReadings, problem string, status int) error {
	view := readingsView{Job: job, Source: strings.TrimPrefix(choice.ask.source, httpsPrefix), Problem: problem}
	for _, reading := range choice.choices {
		sub := wholeRepository
		if reading.Path != "" {
			sub = fmt.Sprintf(referenceFolderSub, reading.Path)
		}
		view.Choices = append(view.Choices, option{Value: reading.Ref, Label: reading.Ref, Sub: sub, Selected: reading.Ref == request.PostFormValue(fieldReference)})
	}
	page := server.page(request, current, referenceTitle).flow(stepAnalyse)
	page.Data = view
	return server.render(writer, status, pageReadings, page)
}

// chooseReading starts the generation again with the reading chosen as
// its ref.
func (server *Server) chooseReading(writer http.ResponseWriter, request *http.Request, current *visit) error {
	running, err := server.job(request)
	if err != nil {
		return err
	}
	choice := running.snapshot().Readings
	if choice == nil {
		return badRequest(noReferenceChoice)
	}
	chosen := request.PostFormValue(fieldReference)
	offered := slices.ContainsFunc(choice.choices, func(reading fetch.RefChoice) bool { return reading.Ref == chosen })
	problem := referenceUnchosen
	if offered {
		ask := choice.ask
		ask.ref = chosen
		err = server.launch(writer, request, current, ask)
		if err == nil {
			return nil
		}
		_, problem = intakeFailure(err)
	}
	return server.renderReadings(writer, request, current, running.ID, choice, problem, http.StatusBadRequest)
}
