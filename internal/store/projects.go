package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/aiulian25/composewright/internal/composefile"
)

const (
	StatusGenerated  = "generated"
	StatusBlocked    = "blocked"
	StatusPassed     = "passed"
	StatusFailed     = "failed"
	StatusNeedsHuman = "needs_human"
)

type Project struct {
	Labels               []string  `json:"labels,omitempty"`
	PinOrder             int       `json:"pin_order,omitempty"`
	OrganizationRevision int64     `json:"-"`
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	Slug                 string    `json:"slug"`
	SourceKind           string    `json:"source_kind"`
	SourceURL            string    `json:"source_url"`
	SourceRef            string    `json:"source_ref"`
	SourceCommit         string    `json:"source_commit"`
	SourceOwner          string    `json:"source_owner"`
	Status               string    `json:"status"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// ProjectSummary is a project with the facts `list` shows about its latest
// generation.
type ProjectSummary struct {
	Project
	Generations int    `json:"generations"`
	Engine      string `json:"engine"`
	Images      string `json:"images"`
}

// PublishedPort is a host port the latest version of a project publishes.
type PublishedPort struct {
	Project string
	Version int
	Port    int
}

// latestComposeFile names the stored compose.yaml for compose-go's errors.
const latestComposeFile = "compose.yaml"

// projectNamePattern is what a project may be called. The name also names
// the folder its runs and logs live in, so it holds no path separator.
var projectNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidProjectName reports whether name can name a project.
func ValidProjectName(name string) bool {
	return projectNamePattern.MatchString(name)
}

const (
	projectColumns        = `id, name, slug, source_kind, source_url, source_ref, source_commit, source_owner, status, created_at, updated_at`
	projectColumnsAliased = `p.id, p.name, p.slug, p.source_kind, p.source_url, p.source_ref, p.source_commit, p.source_owner, p.status, p.created_at, p.updated_at`
)

// SaveProject creates the project, or updates the source and status of the
// project with the same name so regenerating keeps history in one place.
// Organization is managed separately by OrganizeProject and is kept intact.
func (store *Store) SaveProject(ctx context.Context, project Project) (Project, error) {
	var saved Project
	err := store.transaction(ctx, func(transaction *sql.Tx) error {
		var err error
		saved, err = upsertProject(ctx, transaction, project)
		return err
	})
	return saved, err
}

func upsertProject(ctx context.Context, transaction *sql.Tx, project Project) (Project, error) {
	existing, err := findProject(ctx, transaction, project.Name)
	now := time.Now()
	if errors.Is(err, ErrNotFound) {
		project.Labels, project.PinOrder, project.OrganizationRevision = nil, 0, 0
		project.ID, project.CreatedAt, project.UpdatedAt = newID(), now, now
		_, err = transaction.ExecContext(ctx, `INSERT INTO projects (`+projectColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			project.ID, project.Name, project.Slug, project.SourceKind, project.SourceURL, project.SourceRef,
			project.SourceCommit, project.SourceOwner, project.Status, unix(now), unix(now))
		return project, err
	}
	if err != nil {
		return Project{}, err
	}
	project.ID, project.Slug, project.CreatedAt, project.UpdatedAt = existing.ID, existing.Slug, existing.CreatedAt, now
	project.Labels, project.PinOrder, project.OrganizationRevision = existing.Labels, existing.PinOrder, existing.OrganizationRevision
	_, err = transaction.ExecContext(ctx, `UPDATE projects SET source_kind=?, source_url=?, source_ref=?, source_commit=?,
		source_owner=?, status=?, updated_at=? WHERE id=?`,
		project.SourceKind, project.SourceURL, project.SourceRef, project.SourceCommit, project.SourceOwner, project.Status, unix(now), project.ID)
	return project, err
}

// SetProjectStatus sets the status a test of generationID earned, only
// while it is the project's latest version: a run of an older version
// finishing late never speaks for a newer one.
func (store *Store) SetProjectStatus(ctx context.Context, projectID, generationID, status string) error {
	return setProjectStatus(ctx, store.database, projectID, generationID, status)
}

// executor runs a statement: the database, or a transaction on it.
type executor interface {
	ExecContext(ctx context.Context, query string, arguments ...any) (sql.Result, error)
}

func setProjectStatus(ctx context.Context, database executor, projectID, generationID, status string) error {
	_, err := database.ExecContext(ctx, `UPDATE projects SET status=?, updated_at=? WHERE id=? AND ? = (SELECT id FROM generations
		WHERE project_id=? ORDER BY created_at DESC, rowid DESC LIMIT 1)`, status, unix(time.Now()), projectID, generationID, projectID)
	return err
}

// FindProject looks a project up by name, slug or full id.
func (store *Store) FindProject(ctx context.Context, reference string) (Project, error) {
	return findProject(ctx, store.reader(), reference)
}

// rowQuerier is the database, or a transaction a lookup takes part in.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, arguments ...any) *sql.Row
}

func findProject(ctx context.Context, querier rowQuerier, reference string) (Project, error) {
	row := querier.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE name=? OR slug=? OR id=?`,
		reference, reference, reference)
	project, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("project %q: %w", reference, ErrNotFound)
	}
	if err == nil {
		err = readOrganization(ctx, querier, &project)
	}
	return project, err
}

func (store *Store) ListProjects(ctx context.Context) ([]ProjectSummary, error) {
	rows, err := store.reader().QueryContext(ctx, `SELECT `+projectColumnsAliased+`,
		(SELECT COUNT(*) FROM generations g WHERE g.project_id = p.id),
		COALESCE((SELECT engine FROM generations g WHERE g.project_id = p.id ORDER BY created_at DESC, rowid DESC LIMIT 1), ''),
		COALESCE((SELECT GROUP_CONCAT(i.reference, ' ') FROM images i WHERE i.generation_id =
			(SELECT id FROM generations g WHERE g.project_id = p.id ORDER BY created_at DESC, rowid DESC LIMIT 1)), '')
		,COALESCE(o.labels_json,'[]'),COALESCE(o.pin_order,0),COALESCE(o.revision,0)
		FROM projects p LEFT JOIN project_organization o ON o.project_id=p.id ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var summaries []ProjectSummary
	for rows.Next() {
		var summary ProjectSummary
		var created, updated int64
		var labels string
		project := &summary.Project
		if err := rows.Scan(&project.ID, &project.Name, &project.Slug, &project.SourceKind, &project.SourceURL, &project.SourceRef,
			&project.SourceCommit, &project.SourceOwner, &project.Status, &created, &updated,
			&summary.Generations, &summary.Engine, &summary.Images, &labels, &project.PinOrder, &project.OrganizationRevision); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(labels), &project.Labels); err != nil {
			return nil, err
		}
		project.CreatedAt, project.UpdatedAt = fromUnix(created), fromUnix(updated)
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

// PublishedPorts are the host ports every project's latest compose.yaml
// publishes, read from the file as docker compose up reads it. A file that
// no longer loads publishes nothing here.
func (store *Store) PublishedPorts(ctx context.Context) ([]PublishedPort, error) {
	rows, err := store.reader().QueryContext(ctx, `SELECT p.name, g.number, g.compose_yaml FROM projects p
		JOIN generations g ON g.id = (SELECT id FROM generations latest WHERE latest.project_id = p.id ORDER BY created_at DESC, rowid DESC LIMIT 1)
		ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var published []PublishedPort
	for rows.Next() {
		var name, compose string
		var version int
		if err := rows.Scan(&name, &version, &compose); err != nil {
			return nil, err
		}
		for _, port := range hostPorts(ctx, compose) {
			published = append(published, PublishedPort{Project: name, Version: version, Port: port})
		}
	}
	return published, rows.Err()
}

func hostPorts(ctx context.Context, compose string) []int {
	project, err := composefile.Load(ctx, latestComposeFile, []byte(compose), nil, false)
	if err != nil {
		return nil
	}
	var ports []int
	for _, service := range project.Services {
		for _, port := range service.Ports {
			ports = append(ports, composefile.HostPorts(port.Published)...)
		}
	}
	return ports
}

// DeleteProject removes the project; generations, images and every sealed
// secret go with it through ON DELETE CASCADE.
func (store *Store) DeleteProject(ctx context.Context, projectID string) error {
	result, err := store.database.ExecContext(ctx, `DELETE FROM projects WHERE id=?`, projectID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	return nil
}

type rowScanner interface {
	Scan(destinations ...any) error
}

func scanProject(row rowScanner) (Project, error) {
	var project Project
	var created, updated int64
	err := row.Scan(&project.ID, &project.Name, &project.Slug, &project.SourceKind, &project.SourceURL, &project.SourceRef,
		&project.SourceCommit, &project.SourceOwner, &project.Status, &created, &updated)
	project.CreatedAt, project.UpdatedAt = fromUnix(created), fromUnix(updated)
	return project, err
}
