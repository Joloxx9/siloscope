package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestServiceOutageAlertWaits(t *testing.T) {
	service := &notificationService{
		path:  filepath.Join(t.TempDir(), "notifications.json"),
		queue: make(chan pushDelivery, 8),
		store: notificationStore{Devices: map[string]*notificationDevice{"phone": {Rules: notificationRules{ServiceDown: true}}}},
	}
	start := time.Now()
	observe := func(from, to time.Duration, healthy bool) {
		for at := from; at <= to; at += 10 * time.Second {
			service.observeService("Silo", "Silo", &healthy, start.Add(at))
		}
	}
	// Down for just under three minutes, then back: no alert at all.
	observe(0, 170*time.Second, false)
	observe(180*time.Second, 180*time.Second, true)
	if len(service.queue) != 0 {
		t.Fatalf("a short outage queued %d alerts", len(service.queue))
	}
	// Three minutes down raises one alert, and recovery one more.
	observe(190*time.Second, 360*time.Second, false)
	if len(service.queue) != 0 {
		t.Fatal("the alert came before three minutes")
	}
	observe(370*time.Second, 500*time.Second, false)
	if len(service.queue) != 1 {
		t.Fatalf("a long outage queued %d alerts, want 1", len(service.queue))
	}
	observe(510*time.Second, 520*time.Second, true)
	if len(service.queue) != 2 {
		t.Fatalf("recovery left %d alerts queued, want 2", len(service.queue))
	}
}
