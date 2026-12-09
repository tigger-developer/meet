// ABOUTME: Exercises W025 webhook, retry and mail boundaries using local endpoints.
// ABOUTME: Each poll reopens the same state, as a fresh Exodan timer process does.
package regression

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/tigger-developer/meet/internal/server"
)

type transferFixture struct {
	cfg    server.Config
	hook   *httptest.Server
	now    atomic.Int64
	source *httptest.Server
	gets   atomic.Int32
	fail   atomic.Bool
	spool  string
}

const transferContent = "meeting artefact\r\n\x00\xff"

var initialTime = time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)

func newTransferFixture(t *testing.T) *transferFixture {
	t.Helper()
	f := &transferFixture{spool: t.TempDir()}
	f.now.Store(initialTime.UnixMilli())
	adapter := filepath.Join(t.TempDir(), "sendmail")
	writeFile := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(adapter, `#!/bin/sh
set -eu
dest=$(mktemp "$MAIL_CAPTURE/message.XXXXXXXX")
printf '%s\n' "$@" > "$dest.args"
cat > "$dest"
if [ -e "$MAIL_CAPTURE/reject-status" ]; then
  echo 'recipient rejected' >&2
  exit 1
fi
if [ -e "$MAIL_CAPTURE/unknown" ]; then
  echo 'acceptance is unknown' >&2
  exit 1
fi
if [ -e "$MAIL_CAPTURE/reject" ] && grep -iq '^Content-Type: multipart/mixed' "$dest"; then
  echo 'recipient rejected' >&2
  exit 1
fi
`, 0700)
	sender := filepath.Join(t.TempDir(), "sender")
	writeFile(sender, "meet@example.test\n", 0600)
	t.Setenv("SENDMAIL_PATH", adapter)
	t.Setenv("MAIL_DEFAULT_SENDER_PATH", sender)
	t.Setenv("MAIL_DEFAULT_SENDER_DOMAIN", "example.test")
	t.Setenv("MAIL_CAPTURE", f.spool)
	f.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.gets.Add(1)
		if f.fail.Load() {
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, "truncated")
			return
		}
		io.WriteString(w, transferContent)
	}))
	t.Cleanup(f.source.Close)
	cf := fakeStreamServer(t)
	f.cfg = server.Config{DataDir: t.TempDir(), WebhookToken: testWebhookToken, NotificationRecipient: "operator@example.test",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), PlayerBaseURL: "https://player.example.test/",
		Stream: server.NewStreamClient(server.StreamConfig{AccountID: "test", APIToken: "fake", APIBase: cf.server.URL}, nil),
		Now:    func() time.Time { return time.UnixMilli(f.now.Load()).UTC() }}
	var err error
	f.cfg.Recordings, err = server.NewRecordingsLog(f.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	f.hook = httptest.NewServer(server.New(f.cfg).Handler())
	t.Cleanup(f.hook.Close)
	return f
}
func (f *transferFixture) post(t *testing.T, kind string, stamp time.Time) {
	t.Helper()
	event := map[string]any{"eventType": kind, "idempotencyKey": "key-" + kind, "sessionId": "session", "timestamp": stamp.UnixMilli(), "fqn": "app/room",
		"data": map[string]any{"preAuthenticatedLink": f.source.URL + "/example.txt", "startTimestamp": initialTime.UnixMilli(), "durationSec": 60}}
	body, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	res := postWebhook(t, f.hook.URL, string(body))
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("expected accepted %s hook, got %s", kind, res.Status)
	}
}
func (f *transferFixture) messages(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.spool, "message.*"))
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	for _, p := range paths {
		if strings.HasSuffix(p, ".args") {
			continue
		}
		args, err := os.ReadFile(p + ".args")
		if err != nil {
			continue
		}
		if string(args) != "--from\nmeet@example.test\noperator@example.test\n" {
			t.Fatalf("unexpected envelope: %q", args)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > 0 {
			result = append(result, string(b))
		}
	}
	return result
}
func (f *transferFixture) await(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		m := f.messages(t)
		if len(m) >= n {
			// Adapter input is visible before queue acceptance is committed.
			// Wait for the worker to release its documented process lock before
			// advancing simulated time or checking the durable receipt.
			locks, err := filepath.Glob(filepath.Join(f.cfg.DataDir, "transfers", "jobs", "*", "worker.lock"))
			if err != nil {
				t.Fatal(err)
			}
			for _, lock := range locks {
				fd, err := os.Open(lock)
				if err != nil {
					t.Fatal(err)
				}
				err = syscall.Flock(int(fd.Fd()), syscall.LOCK_SH)
				closeErr := fd.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("waiting for durable transfer result: %v %v", err, closeErr)
				}
			}
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("wanted %d report(s), saw %d; source requests %d", n, len(m), f.gets.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func (f *transferFixture) poll(t *testing.T, offset time.Duration) {
	t.Helper()
	f.now.Store(initialTime.Add(offset).UnixMilli())
	_ = server.PollTransfers(f.cfg)
}

var artefacts = []string{"CHAT_UPLOADED", "TRANSCRIPTION_UPLOADED", "RECORDING_UPLOADED"}

func TestTransferTimerCommand_RT025_1(t *testing.T) {
	f := newTransferFixture(t)
	// Timestamp the initial attempt six minutes ago; the real poller's clock
	// should see just the first retry slot. No clock flag is needed in production.
	start := time.Now().UTC().Add(-6 * time.Minute)
	f.now.Store(start.UnixMilli())
	f.fail.Store(true)
	f.post(t, "CHAT_UPLOADED", start)
	f.await(t, 1)
	config := filepath.Join(t.TempDir(), "host.yaml")
	if err := os.WriteFile(config, []byte("recording:\n  notification-recipient: operator@example.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.fail.Store(false)
	for i := 0; i < 2; i++ {
		cmd := exec.Command(meetBin, "retry-transfers", "--config", config)
		cmd.Env = append(os.Environ(), "STATE_DIRECTORY="+f.cfg.DataDir)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("timer CLI: %v: %s", err, b)
		}
	}
	if len(f.messages(t)) != 3 || f.gets.Load() != 2 {
		t.Fatalf("after two polls: %d messages and %d fetches", len(f.messages(t)), f.gets.Load())
	}
}

func TestTransferDestinationRetries_RT025_2(t *testing.T) {
	for _, kind := range artefacts {
		t.Run(kind, func(t *testing.T) {
			f := newTransferFixture(t)
			var streamPosts atomic.Int32
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				streamPosts.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer bad.Close()
			if kind == "RECORDING_UPLOADED" {
				f.cfg.Stream = server.NewStreamClient(server.StreamConfig{AccountID: "test", APIToken: "fake", APIBase: bad.URL}, nil)
				hook := httptest.NewServer(server.New(f.cfg).Handler())
				t.Cleanup(hook.Close)
				f.hook = hook
			} else if err := os.WriteFile(filepath.Join(f.spool, "reject"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			f.post(t, kind, initialTime)
			perAttempt := 1
			if kind != "RECORDING_UPLOADED" {
				perAttempt = 2
			} // attachment and separate failure notice
			f.await(t, 1+perAttempt)
			for i, offset := range []time.Duration{5 * time.Minute, time.Hour, 3 * time.Hour, 12 * time.Hour, 25 * time.Hour} {
				f.poll(t, offset)
				if got := len(f.messages(t)); got != 1+(i+2)*perAttempt {
					t.Fatalf("destination at %v: got %d submissions", offset, got)
				}
			}
			before := len(f.messages(t))
			f.poll(t, 26*time.Hour)
			if f.gets.Load() != 1 || len(f.messages(t)) != before {
				t.Fatalf("exhausted destination repeated work")
			}
			if kind == "RECORDING_UPLOADED" && streamPosts.Load() != 6 {
				t.Fatalf("got %d Stream attempts", streamPosts.Load())
			}
		})
	}
}

func TestTransferRetrySchedule_RT025_1(t *testing.T) {
	for _, kind := range artefacts {
		t.Run(kind, func(t *testing.T) {
			f := newTransferFixture(t)
			f.fail.Store(true)
			f.post(t, kind, initialTime)
			f.await(t, 1)
			f.post(t, kind, initialTime)
			offsets := []time.Duration{5 * time.Minute, time.Hour, 3 * time.Hour, 12 * time.Hour, 22 * time.Hour}
			for i, offset := range offsets {
				f.poll(t, offset-time.Millisecond)
				if got := int(f.gets.Load()); got != i+1 {
					t.Fatalf("early/duplicate request %d before %v", got, offset)
				}
				f.poll(t, offset)
				m := f.await(t, i+2)
				if int(f.gets.Load()) != i+2 || len(m) != i+2 {
					t.Fatalf("slot %v: gets=%d messages=%d", offset, f.gets.Load(), len(m))
				}
			}
			f.poll(t, 23*time.Hour)
			if f.gets.Load() != 6 || len(f.messages(t)) != 6 {
				t.Fatal("retried exhausted transfer")
			}
		})
	}
}

func TestTransferCatchupExpiry_RT025_1(t *testing.T) {
	for _, elapsed := range []time.Duration{13 * time.Hour, 25 * time.Hour} {
		t.Run(elapsed.String(), func(t *testing.T) {
			f := newTransferFixture(t)
			f.fail.Store(true)
			f.post(t, "CHAT_UPLOADED", initialTime)
			f.await(t, 1)
			f.post(t, "ROOM_DESTROYED", initialTime)
			f.now.Store(initialTime.Add(elapsed).UnixMilli())
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); _ = server.PollTransfers(f.cfg) }()
			}
			wg.Wait()
			want := int32(2)
			if elapsed > 24*time.Hour {
				want = 1
			}
			if f.gets.Load() != want {
				t.Fatalf("got %d fetches, want %d", f.gets.Load(), want)
			}
			if len(f.messages(t)) != 2 {
				t.Fatal("missing or duplicate catch-up/terminal report")
			}
		})
	}
}
func TestTransferContents_RT025_2(t *testing.T) {
	for _, kind := range artefacts {
		t.Run(kind, func(t *testing.T) {
			f := newTransferFixture(t)
			f.fail.Store(true)
			f.post(t, kind, initialTime)
			f.await(t, 1)
			f.fail.Store(false)
			f.poll(t, 5*time.Minute)
			m := f.await(t, 3)
			if len(m) != 3 || f.gets.Load() != 2 {
				t.Fatalf("messages=%d gets=%d", len(m), f.gets.Load())
			}
			ids := map[string]bool{}
			found := false
			for _, raw := range m {
				msg, err := mail.ReadMessage(strings.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				id := msg.Header.Get("Message-ID")
				if id == "" || ids[id] {
					t.Fatalf("missing/duplicate message identity %q", id)
				}
				ids[id] = true
				if msg.Header.Get("To") != "operator@example.test" || strings.Contains(raw, f.source.URL) {
					t.Fatal("unsafe status message")
				}
				if kind == "RECORDING_UPLOADED" {
					if strings.Contains(raw, "https://player.example.test/test-stream-uid") {
						found = true
					}
					continue
				}
				mt, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
				if mt != "multipart/mixed" {
					continue
				}
				reader := multipart.NewReader(msg.Body, params["boundary"])
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					if part.FileName() == "" {
						continue
					}
					data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(data, []byte(transferContent)) {
						t.Fatalf("attachment %q", data)
					}
					found = true
				}
			}
			if !found {
				t.Fatal("success mail missing link or original attachment")
			}
			if kind == "RECORDING_UPLOADED" {
				rows, err := f.cfg.Recordings.All()
				if err != nil || len(rows) != 1 {
					t.Fatalf("receipt rows=%v error=%v", rows, err)
				}
			}
		})
	}
}
