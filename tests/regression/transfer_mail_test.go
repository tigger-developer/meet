// ABOUTME: Exercises durable notification outcomes separately from video archival.
package regression

import (
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTransferAmbiguousMail_RT025_2(t *testing.T) {
	f := newTransferFixture(t)
	if err := os.WriteFile(filepath.Join(f.spool, "unknown"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.post(t, "RECORDING_UPLOADED", initialTime)
	messages := f.await(t, 2)
	f.poll(t, time.Hour)
	f.poll(t, 24*time.Hour)
	if got := len(f.messages(t)); got != len(messages) {
		t.Fatalf("ambiguous mail resubmitted: %d attempts", got)
	}
	entries, err := f.cfg.Recordings.All()
	if err != nil || len(entries) != 1 {
		t.Fatalf("receipt lost: %v %v", entries, err)
	}
}

func TestTransferFailureReport_RT025_1(t *testing.T) {
	f := newTransferFixture(t)
	f.fail.Store(true)
	f.post(t, "CHAT_UPLOADED", initialTime)
	raw := f.await(t, 1)[0]
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"room", "chat", "download", "fail", "1", initialTime.Add(5 * time.Minute).Format(time.RFC3339)} {
		if !strings.Contains(strings.ToLower(raw), strings.ToLower(part)) {
			t.Fatalf("missing %q in first failure report", part)
		}
	}
	if m.Header.Get("Message-ID") == "" || strings.Contains(raw, f.source.URL) {
		t.Fatal("missing report ID or disclosed source URL")
	}
}
