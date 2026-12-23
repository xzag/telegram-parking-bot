package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaintenanceModes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "parking.db")
	t.Setenv("DB_PATH", path)
	t.Setenv("BOT_TOKEN", "offline-test-only")
	t.Setenv("PARKING_SPOTS", " 1, 2,1 , , ")
	ctx := t.Context()

	for _, args := range [][]string{{"-check"}, {"-require-db"}, {"-backup", ""}, {"-backup", path, "-check"}} {
		if err := run(ctx, args); err == nil {
			t.Fatalf("unexpected success: %q", args)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("maintenance command created a missing DB")
	}
	if err := run(ctx, []string{"-init-db"}); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"-init-db"}); err == nil {
		t.Fatal("reinitialized an existing DB")
	}
	t.Setenv("PARKING_SPOTS", "2,1")
	if err := run(ctx, []string{"-check"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PARKING_SPOTS", "3,4")
	if err := run(ctx, []string{"-check"}); err == nil {
		t.Fatal("missed different spot configuration")
	}

	copyPath := filepath.Join(dir, "snapshot.db")
	t.Setenv("BOT_TOKEN", "")
	t.Setenv("PARKING_SPOTS", "")
	if err := run(ctx, []string{"-backup", copyPath}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DB_PATH", copyPath)
	t.Setenv("BOT_TOKEN", "offline-test-only")
	t.Setenv("PARKING_SPOTS", "1,2")
	if err := run(ctx, []string{"-check"}); err != nil {
		t.Fatalf("preflight changed active spots: %v", err)
	}
}

func TestInvalidConfigDoesNotTouchDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parking.db")
	t.Setenv("DB_PATH", path)
	for _, tc := range []struct{ token, spots string }{
		{"", "1"},
		{"offline-test-only", " , ,"},
		{"offline-test-only", strings.Repeat("Я", 30)},
	} {
		t.Setenv("BOT_TOKEN", tc.token)
		t.Setenv("PARKING_SPOTS", tc.spots)
		if err := run(t.Context(), []string{"-init-db"}); err == nil {
			t.Fatal("invalid configuration accepted")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("database created before configuration validation")
		}
	}
}
