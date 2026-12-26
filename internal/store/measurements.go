package store

import (
	"context"
	"time"
)

// keptMeasurements is how many runs' measurements are kept: enough for
// percentiles over months of use, small enough to read in one go.
const keptMeasurements = 2000

// Measurement is the compact summary of one run: which project it was
// for, what kind of run, and its durations and counts as JSON. It holds no
// file content, variable or secret.
type Measurement struct {
	Project   string
	Kind      string
	Summary   string
	CreatedAt time.Time
}

// AddMeasurement stores a run's summary and drops the oldest past
// keptMeasurements.
func (store *Store) AddMeasurement(ctx context.Context, measurement Measurement) error {
	_, err := store.database.ExecContext(ctx, `INSERT INTO measurements (id, project, kind, summary_json, created_at) VALUES (?,?,?,?,?)`,
		newID(), measurement.Project, measurement.Kind, measurement.Summary, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	_, err = store.database.ExecContext(ctx, `DELETE FROM measurements WHERE id NOT IN
		(SELECT id FROM measurements ORDER BY created_at DESC, rowid DESC LIMIT ?)`, keptMeasurements)
	return err
}

// Measurements are the newest runs' summaries, newest first, at most
// limit of them.
func (store *Store) Measurements(ctx context.Context, limit int) ([]Measurement, error) {
	rows, err := store.reader().QueryContext(ctx, `SELECT project, kind, summary_json, created_at FROM measurements
		ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var measurements []Measurement
	for rows.Next() {
		var measurement Measurement
		var created int64
		if err := rows.Scan(&measurement.Project, &measurement.Kind, &measurement.Summary, &created); err != nil {
			return nil, err
		}
		measurement.CreatedAt = time.UnixMilli(created)
		measurements = append(measurements, measurement)
	}
	return measurements, rows.Err()
}
