package main

import (
	"context"
	"net/mail"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreBroadcastLifecycle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db", "siloscope.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.createBroadcast(ctx, "email", "Przerwa", "Serwer będzie wyłączony", []broadcastRecipient{
		{Target: "a@example.com", Label: "a"}, {Target: "b@example.com", Label: "b"}, {Target: "c@example.com", Label: "c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.updateRecipient(ctx, id, 0, "sent", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.updateRecipient(ctx, id, 1, "failed", "rejected"); err != nil {
		t.Fatal(err)
	}
	s.db.Close()

	// Reopening runs no migration twice and fails what a crash left pending.
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recoverBroadcasts(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := s.getBroadcast(ctx, id)
	if err != nil || record == nil {
		t.Fatalf("getBroadcast = %v, %v", record, err)
	}
	if record.Sent != 1 || record.Failed != 2 || record.Pending != 0 || record.FinishedAt == nil || len(record.Recipients) != 3 || record.Recipients[1].Error != "rejected" {
		t.Fatalf("unexpected record %+v", record)
	}
	list, err := s.listBroadcasts(ctx, 10)
	if err != nil || len(list) != 1 || list[0].Body != "Serwer będzie wyłączony" {
		t.Fatalf("listBroadcasts = %+v, %v", list, err)
	}
}

func TestBuildMessageEncodesSubjectAndStripsHeaderBreaks(t *testing.T) {
	message := string(buildMessage(mail.Address{Name: "Silo", Address: "silo@example.com"}, mail.Address{Address: "a@example.com"}, "Przerwa świąteczna\r\nBcc: x@example.com", "Linia 1\nLinia 2"))
	header, body, _ := strings.Cut(message, "\r\n\r\n")
	if strings.Contains(header, "\r\nBcc:") || !strings.Contains(header, "Subject: =?utf-8?q?") {
		t.Fatalf("unsafe or unencoded header:\n%s", header)
	}
	if body != "Linia 1\r\nLinia 2\r\n" {
		t.Fatalf("body = %q", body)
	}
}
