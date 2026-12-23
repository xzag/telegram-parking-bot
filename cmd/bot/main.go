package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"parking/internal/storage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("parking-bot", flag.ContinueOnError)
	var backup string
	flags.Func("backup", "write a verified SQLite snapshot to a new file and exit", func(value string) error {
		if value == "" {
			return errors.New("backup destination is required")
		}
		backup = value
		return nil
	})
	check := flags.Bool("check", false, "check configuration and existing database offline and exit")
	initDB := flags.Bool("init-db", false, "create a new database offline and exit")
	requireDB := flags.Bool("require-db", false, "refuse to start with a missing database")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || flags.NFlag() > 1 {
		return errors.New("use only one of -backup FILE, -check, -init-db, -require-db")
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "parking.db"
	}

	if backup != "" {
		info, err := storage.Backup(ctx, dbPath, backup)
		if err != nil {
			return err
		}
		log.Printf("backup verified: %s", info)
		return nil
	}

	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return errors.New("BOT_TOKEN is required")
	}

	spots := parseSpots(os.Getenv("PARKING_SPOTS"))
	if len(spots) == 0 {
		return errors.New("PARKING_SPOTS is required")
	}
	for _, spot := range spots {
		// Telegram limits callback data to 64 bytes. Old booking IDs include
		// a 19-digit timestamp and the original spot name after a hyphen.
		if len(spot) > 42 {
			return errors.New("a PARKING_SPOTS entry exceeds 42 bytes")
		}
	}
	if *check {
		info, err := storage.Check(ctx, dbPath, spots)
		if err != nil {
			return err
		}
		log.Printf("offline check OK: %s", info)
		return nil
	}

	mode := storage.OpenOrCreate
	switch {
	case *initDB:
		mode = storage.CreateOnly
	case *requireDB:
		mode = storage.ExistingOnly
	}
	store, err := storage.Open(dbPath, mode)
	if err != nil {
		return fmt.Errorf("open DB_PATH %q: %w", dbPath, err)
	}
	defer store.Close()
	if *initDB {
		return store.SyncSpots(ctx, spots)
	}

	bot, err := newBot(ctx, token)
	if err != nil {
		return fmt.Errorf("getMe: %w", telegramError(err))
	}
	if err := store.SyncSpots(ctx, spots); err != nil {
		return fmt.Errorf("sync spots: %w", err)
	}
	return poll(ctx, bot, store)
}

// The packaged service uses Type=notify. A successful exec alone does not
// prove that the configured token works or that polling is available.
func notifyReady() error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return nil
	}
	conn, err := net.Dial("unixgram", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write([]byte("READY=1"))
	return err
}

func parseSpots(raw string) []string {
	parts := strings.Split(raw, ",")

	result := make([]string, 0, len(parts))
	seen := make(map[string]struct{})

	for _, part := range parts {
		spot := strings.TrimSpace(part)
		if spot == "" {
			continue
		}

		if _, ok := seen[spot]; ok {
			continue
		}

		seen[spot] = struct{}{}
		result = append(result, spot)
	}

	return result
}
