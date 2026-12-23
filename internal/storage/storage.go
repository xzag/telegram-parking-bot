package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
	_ "time/tzdata"

	_ "modernc.org/sqlite"
)

var (
	ErrSpotAlreadyBooked = errors.New("spot already booked")
	ErrUserAlreadyBooked = errors.New("user already has booking")
	ErrBookingNotFound   = errors.New("booking not found")
	ErrSpotNotFound      = errors.New("spot not found")
	ErrBookingClosed     = errors.New("booking is closed")
	ErrStaleDate         = errors.New("booking date has changed")
)

type Storage struct {
	db  *sql.DB
	loc *time.Location
	now func() time.Time
}

type SpotState struct {
	SpotNumber string
	BookingID  sql.NullString
	UserID     sql.NullInt64
	UserName   sql.NullString
	Username   sql.NullString
}

type Day struct {
	Date  string
	Open  bool
	Spots []SpotState
}

func connect(path, mode string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	db, err := sql.Open("sqlite", u.String()+"?mode="+mode+"&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

const requiredColumns = `SELECT b.id, b.booking_date, b.spot_number, b.telegram_id,
	u.telegram_id, u.name, u.username, s.number, s.active
	FROM bookings b, users u, spots s LIMIT 0`

const insertBooking = `
INSERT INTO bookings(id, booking_date, spot_number, telegram_id)
VALUES (lower(hex(randomblob(16))), ?, ?, ?)
ON CONFLICT(booking_date, spot_number) DO NOTHING
ON CONFLICT(booking_date, telegram_id) DO NOTHING
`

func checkSchema(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, requiredColumns); err != nil {
		return err
	}
	// Preparing this statement without executing it also verifies that both
	// ON CONFLICT targets have matching unique constraints.
	_, err := db.ExecContext(ctx, "EXPLAIN "+insertBooking, "", "", 0)
	return err
}

// Never attach a newly created database to leftover journals of another file.
func checkNoJournals(path string) error {
	for _, suffix := range []string{"-shm", "-wal", "-journal"} {
		if _, err := os.Lstat(path + suffix); err == nil {
			return fmt.Errorf("existing SQLite sidecar: %s%s", path, suffix)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

type OpenMode int

const (
	OpenOrCreate OpenMode = iota
	ExistingOnly
	CreateOnly
)

// Open can bootstrap a fresh installation. On a replacement server a missing
// file must instead abort startup, before Telegram can deliver any updates.
func Open(path string, mode OpenMode) (*Storage, error) {
	loc, err := time.LoadLocation("Asia/Novosibirsk")
	if err != nil {
		return nil, err
	}
	_, err = os.Stat(path)
	fresh := mode == CreateOnly || (errors.Is(err, os.ErrNotExist) && mode == OpenOrCreate)
	if fresh {
		if err := checkNoJournals(path); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	db, err := connect(path, "rw")
	if err != nil {
		return nil, err
	}
	s := &Storage{db: db, loc: loc, now: time.Now}
	if fresh {
		err = s.migrate(context.Background())
	} else {
		err = checkSchema(context.Background(), db)
	}
	if err == nil {
		_, err = db.Exec("PRAGMA journal_mode=WAL")
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open parking database: %w", err)
	}
	return s, nil
}

func (s *Storage) Close() error {
	return s.db.Close()
}

func (s *Storage) migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS users (
    telegram_id INTEGER PRIMARY KEY,
    username TEXT,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS spots (
    number TEXT PRIMARY KEY,
    active INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS bookings (
    id TEXT PRIMARY KEY,
    booking_date TEXT NOT NULL,
    spot_number TEXT NOT NULL REFERENCES spots(number),
    telegram_id INTEGER NOT NULL REFERENCES users(telegram_id),
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,

    UNIQUE (booking_date, spot_number),
    UNIQUE (booking_date, telegram_id)
);

CREATE INDEX IF NOT EXISTS idx_bookings_date ON bookings(booking_date);
`)
	return err
}

func (s *Storage) SyncSpots(ctx context.Context, spots []string) error {
	if len(spots) == 0 {
		return errors.New("empty parking spot list")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `UPDATE spots SET active = 0`); err != nil {
		return err
	}
	for _, spot := range spots {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO spots(number, active)
VALUES (?, 1)
ON CONFLICT(number) DO UPDATE SET active = 1
`, spot); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// Take the time once so that the date and the opening rule agree at midnight.
func (s *Storage) day() Day {
	now := s.now().In(s.loc)
	return Day{Date: now.Format(time.DateOnly), Open: now.Hour() >= 6}
}

func (s *Storage) BookToday(ctx context.Context, date, spotNumber string, telegramID int64, username, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	day := s.day()
	if date != day.Date {
		return ErrStaleDate
	}
	if !day.Open {
		return ErrBookingClosed
	}

	var active bool
	err = tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM spots WHERE number = ? AND active = 1)
`, spotNumber).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return ErrSpotNotFound
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO users(telegram_id, username, name)
VALUES (?, ?, ?)
ON CONFLICT(telegram_id) DO UPDATE SET
    username = excluded.username,
    name = excluded.name
`, telegramID, username, name)
	if err != nil {
		return err
	}

	// Handle only the two expected conflicts. Other database failures must surface.
	res, err := tx.ExecContext(ctx, insertBooking, date, spotNumber, telegramID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		var booked bool
		err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM bookings WHERE booking_date = ? AND telegram_id = ?)
`, date, telegramID).Scan(&booked)
		if err != nil {
			return err
		}
		if booked {
			return ErrUserAlreadyBooked
		}
		return ErrSpotAlreadyBooked
	}
	return tx.Commit()
}

// A stale keyboard must never cancel a replacement booking, even for the same spot.
func (s *Storage) CancelToday(ctx context.Context, telegramID int64, bookingID string) error {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM bookings WHERE booking_date = ? AND telegram_id = ? AND id = ?
`, s.day().Date, telegramID, bookingID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrBookingNotFound
	}
	return nil
}

// Include a removed spot only for its owner so they can still cancel today's booking.
func (s *Storage) TodayState(ctx context.Context, telegramID int64) (Day, error) {
	day := s.day()
	rows, err := s.db.QueryContext(ctx, `
SELECT s.number, b.id, b.telegram_id, u.name, u.username
FROM spots s
LEFT JOIN bookings b
    ON b.spot_number = s.number
   AND b.booking_date = ?
LEFT JOIN users u
    ON u.telegram_id = b.telegram_id
WHERE s.active = 1 OR b.telegram_id = ?
ORDER BY CAST(s.number AS INTEGER), s.number
`, day.Date, telegramID)
	if err != nil {
		return Day{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var item SpotState
		if err := rows.Scan(
			&item.SpotNumber,
			&item.BookingID,
			&item.UserID,
			&item.UserName,
			&item.Username,
		); err != nil {
			return Day{}, err
		}
		day.Spots = append(day.Spots, item)
	}
	return day, rows.Err()
}
