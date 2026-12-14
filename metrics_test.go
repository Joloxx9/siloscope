package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func metricValue(value float64) *float64 { return &value }

func TestMetricHistoryAveragesMinutesAndMarksGaps(t *testing.T) {
	ctx := context.Background()
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	recorder, err := newMetricRecorder(s)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Hour).Add(-30 * time.Minute)
	sample := func(at time.Time, cpu float64) {
		var values metricValues
		values[metricCPU] = metricValue(cpu)
		recorder.observe(ctx, metricHostSource, at, values)
	}
	sample(now, 10)
	sample(now.Add(30*time.Second), 30)
	sample(now.Add(time.Minute), 50)
	// Siloscope was down for five minutes.
	sample(now.Add(7*time.Minute), 70)
	sample(now.Add(8*time.Minute), 0) // flushes minute 7

	series, err := s.metricSeries(ctx, metricHostSource, now, now.Add(time.Hour), time.Minute, now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 4 {
		t.Fatalf("got %d points, want minute 0, minute 1, a gap and minute 7: %+v", len(series), series)
	}
	if got := *series[0].Values[metricCPU]; got != 20 {
		t.Fatalf("minute 0 cpu = %v, want the average 20", got)
	}
	if series[2].Values[metricCPU] != nil || series[2].Timestamp != now.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("expected a null gap point after minute 1, got %+v", series[2])
	}

	// The hourly row for the current hour is kept up to date, so a long
	// range read from hourly rows reaches the latest minute.
	long, err := s.metricSeries(ctx, metricHostSource, now.Add(-30*24*time.Hour), now.Add(time.Hour), 2*time.Hour, now.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(long) != 1 || long[0].Values[metricCPU] == nil || *long[0].Values[metricCPU] != (20+50+70)/3.0 {
		t.Fatalf("hourly series = %+v, want one averaged point", long)
	}

	if err := s.pruneMetrics(ctx, now.Add(time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	series, err = s.metricSeries(ctx, metricHostSource, now, now.Add(time.Hour), time.Minute, now.Add(10*time.Minute))
	if err != nil || len(series) != 0 {
		t.Fatalf("pruned minute rows still listed: %+v, %v", series, err)
	}
}
