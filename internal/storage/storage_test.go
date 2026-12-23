package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const testDate = "2026-12-23"

func testStore(t *testing.T) (*Storage, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "parking.db")
	s, err := Open(path, OpenOrCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.now = func() time.Time { return time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC) }
	if err := s.SyncSpots(t.Context(), []string{"10", "2"}); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func state(t *testing.T, s *Storage, id int64) Day {
	t.Helper()
	day, err := s.TodayState(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return day
}

func TestBookingHoursAndMidnight(t *testing.T) {
	s, path := testStore(t)
	ctx := t.Context()
	instant := time.Date(2026, 12, 22, 22, 59, 59, 0, time.UTC)
	s.now = func() time.Time { return instant }
	if d := state(t, s, 1); d.Open || d.Date != testDate {
		t.Fatalf("05:59 in Novosibirsk: %+v", d)
	}
	book := func(date string) error { return s.BookToday(ctx, date, "2", 1, "ivan", "Иван") }
	if err := book(testDate); !errors.Is(err, ErrBookingClosed) {
		t.Fatalf("before 06:00: %v", err)
	}
	instant = instant.Add(time.Second)
	if err := book(testDate); err != nil {
		t.Fatalf("06:00: %v", err)
	}
	day := state(t, s, 1)
	if !day.Open || day.Spots[0].SpotNumber != "2" || day.Spots[0].UserID.Int64 != 1 {
		t.Fatalf("06:00 in Novosibirsk: %+v", day)
	}

	instant = time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	tomorrow := state(t, s, 1)
	if tomorrow.Date != "2026-12-24" || tomorrow.Open || tomorrow.Spots[0].UserID.Valid {
		t.Fatalf("midnight in Novosibirsk: %+v", tomorrow)
	}
	if err := s.CancelToday(ctx, 1, day.Spots[0].BookingID.String); !errors.Is(err, ErrBookingNotFound) {
		t.Fatalf("yesterday's cancellation: %v", err)
	}
	instant = instant.Add(6 * time.Hour)
	if err := book(testDate); !errors.Is(err, ErrStaleDate) {
		t.Fatalf("yesterday's button: %v", err)
	}
	if err := book(tomorrow.Date); err != nil {
		t.Fatal(err)
	}
	if stats, err := Check(ctx, path, nil); err != nil || stats.Bookings != 2 {
		t.Fatalf("lost history: %v, %v", stats, err)
	}
}

func TestCancellationChecksOwnerAndReservation(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	book := func() string {
		t.Helper()
		if err := s.BookToday(ctx, testDate, "2", 4, "name", "Name"); err != nil {
			t.Fatal(err)
		}
		return state(t, s, 4).Spots[0].BookingID.String
	}
	oldID := book()
	if err := s.CancelToday(ctx, 5, oldID); !errors.Is(err, ErrBookingNotFound) {
		t.Fatalf("other user's booking: %v", err)
	}
	if err := s.CancelToday(ctx, 4, oldID); err != nil {
		t.Fatal(err)
	}
	newID := book()
	if err := s.CancelToday(ctx, 4, oldID); !errors.Is(err, ErrBookingNotFound) {
		t.Fatalf("stale button: %v", err)
	}
	if got := state(t, s, 4).Spots[0].BookingID.String; got != newID || got == "" {
		t.Fatal("replacement booking lost")
	}
}

func TestSpotChangesAndRollback(t *testing.T) {
	s, path := testStore(t)
	ctx := t.Context()
	if err := s.BookToday(ctx, testDate, "2", 1, "one", "One"); err != nil {
		t.Fatal(err)
	}
	if err := s.BookToday(ctx, testDate, "10", 1, "changed", "Changed"); !errors.Is(err, ErrUserAlreadyBooked) {
		t.Fatalf("second spot: %v", err)
	}
	if err := s.BookToday(ctx, testDate, "2", 2, "two", "Two"); !errors.Is(err, ErrSpotAlreadyBooked) {
		t.Fatalf("occupied: %v", err)
	}
	if err := s.SyncSpots(ctx, []string{"10"}); err != nil {
		t.Fatal(err)
	}
	owner := state(t, s, 1)
	if len(owner.Spots) != 2 || owner.Spots[0].Username.String != "one" {
		t.Fatalf("owner must be able to cancel a removed spot: %+v", owner)
	}
	if got := state(t, s, 2).Spots; len(got) != 1 || got[0].SpotNumber != "10" {
		t.Fatalf("removed spot visible: %+v", got)
	}
	if err := s.CancelToday(ctx, 1, owner.Spots[0].BookingID.String); err != nil {
		t.Fatal(err)
	}
	for _, spot := range []string{"2", "nonexistent"} {
		if err := s.BookToday(ctx, testDate, spot, 2, "two", "Two"); !errors.Is(err, ErrSpotNotFound) {
			t.Fatalf("invalid spot %q: %v", spot, err)
		}
	}
	if stats, err := Check(ctx, path, []string{"10"}); err != nil || stats.Users != 1 || stats.Bookings != 0 {
		t.Fatalf("rollback: %v, %v", stats, err)
	}
}

func TestConcurrentBookings(t *testing.T) {
	for _, sameSpot := range []bool{true, false} {
		t.Run(fmt.Sprintf("sameSpot=%t", sameSpot), func(t *testing.T) {
			s, path := testStore(t)
			other, err := Open(path, ExistingOnly)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.now = s.now
			stores := []*Storage{s, other}
			const attempts = 20
			results := make(chan error, attempts)
			var wg sync.WaitGroup
			for i := range attempts {
				wg.Go(func() {
					id, spot := int64(i+1), "2"
					if !sameSpot {
						id, spot = 1, []string{"2", "10"}[i%2]
					}
					results <- stores[i%2].BookToday(t.Context(), testDate, spot, id, "", "Test")
				})
			}
			wg.Wait()
			close(results)
			wantErr := ErrUserAlreadyBooked
			if sameSpot {
				wantErr = ErrSpotAlreadyBooked
			}
			success := 0
			for err := range results {
				if err == nil {
					success++
				} else if !errors.Is(err, wantErr) {
					t.Errorf("unexpected conflict: %v", err)
				}
			}
			if success != 1 {
				t.Fatalf("got %d successful bookings", success)
			}
		})
	}
}

func TestMissingDatabaseIsNotCreatedWhenRequired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if s, err := Open(path, ExistingOnly); err == nil {
		s.Close()
		t.Fatal("unexpected startup with missing database")
	}
	if _, err := Check(t.Context(), path, nil); err == nil {
		t.Fatal("missing DB passes checks")
	}
	if _, err := Backup(t.Context(), path, path+".bak"); err == nil {
		t.Fatal("missing DB was backed up")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source was created: %v", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, ExistingOnly); err == nil {
		s.Close()
		t.Fatal("unexpected startup with empty database")
	}
}
