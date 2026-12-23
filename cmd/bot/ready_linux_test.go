package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestServiceReadyAfterPolling(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "notify")
	listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if errors.Is(err, os.ErrPermission) {
		t.Skip("local sockets are disabled")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	t.Setenv("NOTIFY_SOCKET", socket)
	t.Setenv("BOT_TOKEN", "offline-test-only")
	t.Setenv("DB_PATH", filepath.Join(dir, "parking.db"))
	t.Setenv("PARKING_SPOTS", "A1,A2")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Stub only the transport. Exercise the real Bot API client, startup,
	// readiness datagram and shutdown without using a Telegram account.
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	polls := 0
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.HasSuffix(req.URL.Path, "/getMe"):
			body = `{"ok":true,"result":{"id":1,"is_bot":true,"username":"test_bot"}}`
		case strings.HasSuffix(req.URL.Path, "/getUpdates"):
			polls++
			if err := req.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if polls == 1 {
				if req.PostForm.Get("timeout") != "" {
					t.Fatal("startup waited for a long poll")
				}
				body = `{"ok":true,"result":[]}`
			} else {
				if req.PostForm.Get("timeout") != "30" {
					t.Fatal("long polling not enabled")
				}
				cancel()
				return nil, req.Context().Err()
			}
		default:
			t.Fatal("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if err := run(ctx, []string{"-init-db"}); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"-require-db"}); err != nil {
		t.Fatal(err)
	}
	if err := listener.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [64]byte
	n, _, err := listener.ReadFromUnix(buf[:])
	if err != nil || string(buf[:n]) != "READY=1" || polls != 2 {
		t.Fatalf("readiness %q, polls %d, error %v", buf[:n], polls, err)
	}
}
