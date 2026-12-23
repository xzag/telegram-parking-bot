package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

type Stats struct {
	Users, ActiveSpots, Bookings int
}

func (s Stats) String() string {
	return fmt.Sprintf("users=%d active_spots=%d bookings=%d", s.Users, s.ActiveSpots, s.Bookings)
}

// Check is offline: no migrations, no SyncSpots, no creation of a missing DB.
func Check(ctx context.Context, path string, expectedSpots []string) (Stats, error) {
	db, err := connect(path, "ro")
	if err != nil {
		return Stats{}, err
	}
	defer db.Close()
	if err := checkSchema(ctx, db); err != nil {
		return Stats{}, fmt.Errorf("parking schema: %w", err)
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return Stats{}, err
	}
	if integrity != "ok" {
		return Stats{}, errors.New("SQLite integrity_check failed")
	}
	var invalid bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&invalid); err != nil {
		return Stats{}, err
	}
	if invalid {
		return Stats{}, errors.New("SQLite foreign_key_check failed")
	}

	var stats Stats
	if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM bookings)").Scan(&stats.Users, &stats.Bookings); err != nil {
		return Stats{}, err
	}
	rows, err := db.QueryContext(ctx, "SELECT number FROM spots WHERE active = 1 ORDER BY number")
	if err != nil {
		return Stats{}, err
	}
	defer rows.Close()
	var active []string
	for rows.Next() {
		var spot string
		if err := rows.Scan(&spot); err != nil {
			return Stats{}, err
		}
		active = append(active, spot)
	}
	if err := rows.Err(); err != nil {
		return Stats{}, err
	}
	stats.ActiveSpots = len(active)
	if expectedSpots != nil {
		want := slices.Clone(expectedSpots)
		slices.Sort(want)
		if !slices.Equal(active, want) {
			return Stats{}, errors.New("PARKING_SPOTS differs from active spots in SQLite")
		}
	}
	return stats, nil
}

// Backup includes committed WAL data. Publish the snapshot only after
// validation, without replacing an earlier backup or the live database.
func Backup(ctx context.Context, path, destination string) (Stats, error) {
	db, err := connect(path, "ro")
	if err != nil {
		return Stats{}, err
	}
	defer db.Close()
	temp, err := os.CreateTemp(filepath.Dir(destination), ".parking-*.tmp")
	if err != nil {
		return Stats{}, err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Close(); err != nil {
		return Stats{}, err
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", name); err != nil {
		return Stats{}, fmt.Errorf("SQLite snapshot: %w", err)
	}
	stats, err := Check(ctx, name, nil)
	if err != nil {
		return Stats{}, err
	}
	if err := checkNoJournals(destination); err != nil {
		return Stats{}, err
	}
	if err := os.Link(name, destination); err != nil {
		return Stats{}, err
	}
	return stats, nil
}
