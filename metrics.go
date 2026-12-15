package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Siloscope keeps its own resource history because Silo stores only the
// latest sample for the host and each node. Five-second samples are averaged
// into one row per minute, minute rows are rolled up into hourly rows, and
// charts read whichever resolution covers the requested range.

const (
	metricMinute        = time.Minute
	metricHour          = time.Hour
	minuteRetention     = 7 * 24 * time.Hour
	defaultMetricRetain = 90 * 24 * time.Hour
	nodeHealthFreshness = 45 * time.Second
	// Node history is sampled less often than the host so Silo is asked for
	// its node list only twice a minute while nobody has the panel open.
	nodeMetricInterval    = 30 * time.Second
	metricRollupLookback  = 48 * time.Hour
	metricHostSource      = "host"
	metricNodeSourcePrefx = "node:"
)

// The order matches the metric_samples value columns.
const (
	metricCPU = iota
	metricMemory
	metricDownload
	metricUpload
	metricGPU
	metricJobs
	metricEgress
	metricHealthy
	metricFieldCount
)

var metricColumns = [metricFieldCount]string{"cpu_pct", "mem_pct", "net_rx_bps", "net_tx_bps", "gpu_pct", "jobs", "egress_kbps", "healthy"}

type metricValues [metricFieldCount]*float64

type metricAccumulator struct {
	sum   [metricFieldCount]float64
	count [metricFieldCount]int
	seen  int
}

type metricRecorder struct {
	store     *store
	retention time.Duration
	mu        sync.Mutex
	bucket    time.Time
	sources   map[string]*metricAccumulator
	rolledTo  time.Time
	nodesAt   time.Time
}

func newMetricRecorder(s *store) (*metricRecorder, error) {
	retention := defaultMetricRetain
	if raw := strings.TrimSpace(os.Getenv("METRICS_RETENTION_DAYS")); raw != "" {
		days, err := strconv.Atoi(raw)
		if err != nil || days < 7 || days > 3650 {
			return nil, fmt.Errorf("METRICS_RETENTION_DAYS must be a whole number from 7 to 3650")
		}
		retention = time.Duration(days) * 24 * time.Hour
	}
	return &metricRecorder{store: s, retention: retention, sources: make(map[string]*metricAccumulator)}, nil
}

// observe adds one sample. When the minute changes, the finished minute is
// written and, once an hour, rolled up and pruned.
func (r *metricRecorder) observe(ctx context.Context, source string, at time.Time, values metricValues) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bucket := at.Truncate(metricMinute)
	if !r.bucket.IsZero() && !bucket.Equal(r.bucket) {
		r.flushLocked(ctx)
	}
	r.bucket = bucket
	accumulator := r.sources[source]
	if accumulator == nil {
		accumulator = &metricAccumulator{}
		r.sources[source] = accumulator
	}
	accumulator.seen++
	for index, value := range values {
		if value != nil {
			accumulator.sum[index] += *value
			accumulator.count[index]++
		}
	}
}

func (r *metricRecorder) flushLocked(ctx context.Context) {
	if len(r.sources) > 0 {
		rows := make([]metricRow, 0, len(r.sources))
		for source, accumulator := range r.sources {
			row := metricRow{Source: source, Timestamp: r.bucket.UnixMilli(), Samples: accumulator.seen}
			for index := range metricFieldCount {
				if accumulator.count[index] > 0 {
					average := accumulator.sum[index] / float64(accumulator.count[index])
					row.Values[index] = &average
				}
			}
			rows = append(rows, row)
		}
		if err := r.store.insertMetricMinutes(ctx, rows); err != nil {
			log.Printf("metric history: %v", err)
		}
		r.sources = make(map[string]*metricAccumulator)
	}
	hour := r.bucket.Truncate(metricHour)
	// Keep the current hour's row up to date so long ranges reach "now".
	if err := r.store.rollupMetrics(ctx, hour, r.bucket.Add(metricMinute)); err != nil {
		log.Printf("metric rollup: %v", err)
	}
	if !r.rolledTo.Equal(hour) {
		if err := r.store.rollupMetrics(ctx, hour.Add(-metricRollupLookback), hour); err != nil {
			log.Printf("metric rollup: %v", err)
		}
		if err := r.store.pruneMetrics(ctx, r.bucket.Add(-minuteRetention), r.bucket.Add(-r.retention)); err != nil {
			log.Printf("metric prune: %v", err)
		}
		r.rolledTo = hour
	}
}

type metricRow struct {
	Source    string
	Timestamp int64
	Values    metricValues
	Samples   int
}

func (row metricRow) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, metricFieldCount+1)
	fields["t"] = row.Timestamp
	for index, value := range row.Values {
		fields[metricColumns[index]] = value
	}
	return json.Marshal(fields)
}

func (s *store) insertMetricMinutes(ctx context.Context, rows []metricRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, row := range rows {
		args := []any{row.Source, row.Timestamp}
		for _, value := range row.Values {
			args = append(args, value)
		}
		args = append(args, row.Samples)
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO metric_samples
			(source, resolution, t, cpu_pct, mem_pct, net_rx_bps, net_tx_bps, gpu_pct, jobs, egress_kbps, healthy, samples)
			VALUES (?, 60, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// rollupMetrics rebuilds the hourly rows from minute rows in [from, to).
// Rebuilding is idempotent, so a restart can safely repeat the lookback.
func (s *store) rollupMetrics(ctx context.Context, from, to time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO metric_samples
		(source, resolution, t, cpu_pct, mem_pct, net_rx_bps, net_tx_bps, gpu_pct, jobs, egress_kbps, healthy, samples)
		SELECT source, 3600, (t / 3600000) * 3600000, AVG(cpu_pct), AVG(mem_pct), AVG(net_rx_bps), AVG(net_tx_bps),
			AVG(gpu_pct), AVG(jobs), AVG(egress_kbps), AVG(healthy), SUM(samples)
		FROM metric_samples WHERE resolution = 60 AND t >= ? AND t < ?
		GROUP BY source, t / 3600000`, from.UnixMilli(), to.UnixMilli())
	return err
}

func (s *store) pruneMetrics(ctx context.Context, minutesBefore, hoursBefore time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM metric_samples WHERE (resolution = 60 AND t < ?) OR (resolution = 3600 AND t < ?)`,
		minutesBefore.UnixMilli(), hoursBefore.UnixMilli())
	return err
}

// metricSeries averages stored rows into step-sized buckets over [from, to).
// A bucket missing between two present ones becomes an all-null row, so
// charts draw a gap where Siloscope was not sampling.
func (s *store) metricSeries(ctx context.Context, source string, from, to time.Time, step time.Duration, now time.Time) ([]metricRow, error) {
	resolution := 60
	if from.Before(now.Add(-minuteRetention+metricHour)) || step >= metricHour {
		resolution = 3600
	}
	stepMS := step.Milliseconds()
	rows, err := s.db.QueryContext(ctx, `SELECT (t / ?) * ?, AVG(cpu_pct), AVG(mem_pct), AVG(net_rx_bps), AVG(net_tx_bps),
			AVG(gpu_pct), AVG(jobs), AVG(egress_kbps), AVG(healthy)
		FROM metric_samples WHERE source = ? AND resolution = ? AND t >= ? AND t < ?
		GROUP BY t / ? ORDER BY 1`, stepMS, stepMS, source, resolution, from.UnixMilli(), to.UnixMilli(), stepMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	series := make([]metricRow, 0)
	for rows.Next() {
		var row metricRow
		var values [metricFieldCount]sql.NullFloat64
		if err := rows.Scan(&row.Timestamp, &values[0], &values[1], &values[2], &values[3], &values[4], &values[5], &values[6], &values[7]); err != nil {
			return nil, err
		}
		for index, value := range values {
			if value.Valid {
				number := value.Float64
				row.Values[index] = &number
			}
		}
		// Hourly rows sit at the hour's start; a step finer than the stored
		// resolution would otherwise read as a gap after every point.
		gap := max(stepMS, int64(resolution)*1000)
		if last := len(series) - 1; last >= 0 && row.Timestamp-series[last].Timestamp > 2*gap {
			series = append(series, metricRow{Timestamp: series[last].Timestamp + gap})
		}
		series = append(series, row)
	}
	return series, rows.Err()
}

type metricRange struct {
	span time.Duration
	step time.Duration
}

// Each range yields at most a few hundred points for a 600-unit-wide chart.
var metricRanges = map[string]metricRange{
	"1h":  {time.Hour, time.Minute},
	"6h":  {6 * time.Hour, time.Minute},
	"12h": {12 * time.Hour, 2 * time.Minute},
	"24h": {24 * time.Hour, 5 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 30 * time.Minute},
	"30d": {30 * 24 * time.Hour, 2 * time.Hour},
	"90d": {90 * 24 * time.Hour, 6 * time.Hour},
}

func (a *application) metricsJSON(w http.ResponseWriter, r *http.Request) {
	if a.metrics == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Historia zasobów wymaga DATABASE_PATH")
		return
	}
	name := r.URL.Query().Get("range")
	selected, ok := metricRanges[name]
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "zakres musi być jednym z: 1h, 6h, 12h, 24h, 7d, 30d, 90d")
		return
	}
	source := r.URL.Query().Get("source")
	if source != metricHostSource && (!strings.HasPrefix(source, metricNodeSourcePrefx) || len(source) == len(metricNodeSourcePrefx) || len(source) > 128) {
		writeJSONError(w, http.StatusBadRequest, "źródło musi być host albo node:<id>")
		return
	}
	now := time.Now()
	from := now.Add(-selected.span).Truncate(selected.step)
	series, err := a.store.metricSeries(r.Context(), source, from, now, selected.step, now)
	if err != nil {
		log.Printf("metric history: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się odczytać historii zasobów")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"range":     name,
		"from":      now.Add(-selected.span).UnixMilli(),
		"to":        now.UnixMilli(),
		"step_ms":   selected.step.Milliseconds(),
		"retention": a.metrics.retention.Milliseconds(),
		"samples":   series,
	})
}

type siloNodeSample struct {
	ID              json.RawMessage `json:"id"`
	Enabled         bool            `json:"enabled"`
	Healthy         *bool           `json:"healthy"`
	ActiveJobs      *float64        `json:"active_jobs"`
	EgressKbps      *float64        `json:"egress_kbps"`
	LastHealthCheck string          `json:"last_health_check"`
	LastStats       *struct {
		System *struct {
			CPU         *float64 `json:"cpu_pct"`
			MemoryUsed  *float64 `json:"mem_used_mb"`
			MemoryTotal *float64 `json:"mem_total_mb"`
		} `json:"system"`
		GPU []map[string]any `json:"gpu"`
	} `json:"last_stats"`
}

// recordNodeMetrics stores one sample per enabled node. A node whose health
// check is stale reports as unhealthy and its last resource sample is
// dropped, so an offline node never draws a flat line of old numbers.
func (a *application) recordNodeMetrics(ctx context.Context, now time.Time) {
	a.metrics.mu.Lock()
	due := now.Sub(a.metrics.nodesAt) >= nodeMetricInterval
	if due {
		a.metrics.nodesAt = now
	}
	a.metrics.mu.Unlock()
	if !due {
		return
	}
	body, _, err := a.fetch(ctx, "nodes", "/api/v2/admin/nodes", a.config.cacheTTL)
	if err != nil {
		return
	}
	var nodes []siloNodeSample
	if json.Unmarshal(body, &nodes) != nil {
		return
	}
	for _, node := range nodes {
		id := strings.Trim(string(node.ID), `"`)
		if !node.Enabled || id == "" || id == "null" {
			continue
		}
		checked, err := time.Parse(time.RFC3339Nano, node.LastHealthCheck)
		fresh := err == nil && now.Sub(checked) <= nodeHealthFreshness && checked.Before(now.Add(5*time.Second))
		var values metricValues
		healthy := 0.0
		if fresh && node.Healthy != nil && *node.Healthy {
			healthy = 1
		}
		values[metricHealthy] = &healthy
		values[metricJobs] = node.ActiveJobs
		values[metricEgress] = node.EgressKbps
		if fresh && node.LastStats != nil {
			if system := node.LastStats.System; system != nil {
				values[metricCPU] = system.CPU
				if system.MemoryUsed != nil && system.MemoryTotal != nil && *system.MemoryTotal > 0 {
					memory := *system.MemoryUsed / *system.MemoryTotal * 100
					values[metricMemory] = &memory
				}
			}
			values[metricGPU] = busiestGPU(node.LastStats.GPU)
		}
		a.metrics.observe(ctx, metricNodeSourcePrefx+id, now, values)
	}
}

func busiestGPU(devices []map[string]any) *float64 {
	var busiest *float64
	for _, device := range devices {
		for _, key := range []string{"total_busy_pct", "video_busy_pct", "render_busy_pct"} {
			if value, ok := device[key].(float64); ok && (busiest == nil || value > *busiest) {
				busiest = &value
			}
		}
	}
	return busiest
}
