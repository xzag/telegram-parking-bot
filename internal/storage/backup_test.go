package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupAndRestoreWithActiveWAL(t *testing.T) {
	s, source := testStore(t)
	ctx := t.Context()
	// Use a pre-upgrade booking ID and keep the latest transaction in WAL.
	if _, err := s.db.Exec(`
		PRAGMA wal_autocheckpoint=0;
		PRAGMA wal_checkpoint(TRUNCATE);
		INSERT INTO users(telegram_id, name) VALUES (19, 'User');
		INSERT INTO bookings(id, booking_date, spot_number, telegram_id)
		VALUES ('1798012345678901234-2', '2026-12-23', '2', 19)`); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Stat(source + "-wal"); err != nil || f.Size() == 0 {
		t.Fatal("no frames in WAL")
	}
	dest := filepath.Join(t.TempDir(), "backup #1.db")
	stats, err := Backup(ctx, source, dest)
	if err != nil || stats != (Stats{Users: 1, ActiveSpots: 2, Bookings: 1}) {
		t.Fatalf("backup: %+v, %v", stats, err)
	}
	if f, err := os.Stat(dest); err != nil || f.Mode().Perm() != 0600 {
		t.Fatalf("backup permissions: %v, %v", f, err)
	}
	if _, err := Backup(ctx, source, dest); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing backup not protected: %v", err)
	}
	if _, err := Check(ctx, dest, []string{"10", "3"}); err == nil {
		t.Fatal("wrong spot list passed preflight")
	}
	if _, err := Check(ctx, dest, []string{"2", "10"}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Dir(dest))
	if err != nil || len(files) != 1 {
		t.Fatalf("snapshot is not standalone: %v %v", files, err)
	}

	restored, err := Open(dest, ExistingOnly)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	restored.now = s.now
	legacy := state(t, restored, 19).Spots[0]
	if legacy.UserID.Int64 != 19 || legacy.BookingID.String != "1798012345678901234-2" {
		t.Fatalf("booking from WAL lost: %+v", legacy)
	}
	if err := restored.CancelToday(ctx, 19, legacy.BookingID.String); err != nil {
		t.Fatal(err)
	}
	if err := restored.BookToday(ctx, testDate, "2", 20, "", "New"); err != nil {
		t.Fatal(err)
	}
	if got := state(t, s, 19).Spots[0].UserID.Int64; got != 19 {
		t.Fatalf("source changed: %d", got)
	}
}

func TestInconsistentBackupRejected(t *testing.T) {
	s, source := testStore(t)
	if _, err := s.db.Exec(`
		PRAGMA foreign_keys=OFF;
		INSERT INTO bookings(id, booking_date, spot_number, telegram_id)
		VALUES ('orphan', '2026-12-23', '2', 19)`); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "bad.db")
	if _, err := Backup(t.Context(), source, dest); err == nil {
		t.Fatal("foreign key violation not detected")
	}
	files, err := os.ReadDir(filepath.Dir(dest))
	if err != nil || len(files) != 0 {
		t.Fatalf("failed snapshot left files: %v, %v", files, err)
	}
}

func TestLeftoverJournalsBlockNewFiles(t *testing.T) {
	_, source := testStore(t)
	dest := filepath.Join(t.TempDir(), "parking.db")
	if err := os.WriteFile(dest+"-wal", []byte("leftover"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(t.Context(), source, dest); err == nil {
		t.Fatal("snapshot installed alongside unrelated WAL")
	}
	if s, err := Open(dest, CreateOnly); err == nil {
		s.Close()
		t.Fatal("fresh database installed alongside unrelated WAL")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination was changed: %v", err)
	}
}

func TestRejectSchemaWithoutUniqueness(t *testing.T) {
	s, path := testStore(t)
	if _, err := s.db.Exec(`
		DROP TABLE bookings;
		CREATE TABLE bookings(id TEXT, booking_date TEXT, spot_number TEXT, telegram_id INTEGER);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(t.Context(), path, nil); err == nil {
		t.Fatal("schema without booking constraints passed preflight")
	}
}
