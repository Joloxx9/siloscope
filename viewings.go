package main

import (
	"context"
	"database/sql"
	"fmt"
	"math"
)

// A viewing is one person getting through one movie or episode, however many
// sittings it takes: ten sittings of 6% are one viewing at 60%. History shows
// one row per viewing. Stats count every sitting as a play, and a viewing as a
// full one, which is what ranks titles and people, once its sittings add up to
// countedPercent of the runtime.
//
// Viewings are worked out from the stored attempts on every read, so the rule
// applies to old history too and nothing in the database depends on it.

const (
	countedPercent = 80.0
	// How far before the furthest point a sitting may start and still carry on
	// a finished viewing (its credits); anything earlier is a rewatch.
	finishedSlackSeconds = 300.0
)

type viewing struct {
	id            int64 // the first attempt's play id
	started       int64
	lastActivity  int64 // of the latest attempt
	latest        int64 // the attempt History shows: the latest one with real watching
	latestWatched bool  // latest was watched for a while, or is still open
	attempts      int   // sittings with real watching
	played        float64
	paused        float64
	percent       sql.NullFloat64 // total watched; null when the runtime is unknown
	finished      bool
	counted       int64 // the attempt that made it a full viewing, 0 while it is not
	furthest      float64
	siloDone      bool // Silo marked an attempt completed, by its position
	steps         map[int64]viewingStep
}

// viewingStep is how far a viewing had got after one of its attempts.
type viewingStep struct {
	percent  sql.NullFloat64
	finished bool
}

// loadViewings groups every stored attempt, returning the viewings oldest
// first and the viewing of each play id.
func (s *store) loadViewings(ctx context.Context) ([]*viewing, map[int64]*viewing, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, source, account_id, COALESCE(profile_id, ''), COALESCE(item_id, ''), COALESCE(group_id, id),
			status = 'active', started_at, COALESCE(ended_at, updated_at),
			COALESCE(played_s, CASE WHEN origin = 'plex_history' THEN 0
				ELSE MAX(0, (COALESCE(ended_at, updated_at) - started_at) / 1000.0 - COALESCE(paused_s, 0)) END),
			played_s IS NOT NULL, COALESCE(paused_s, 0), COALESCE(media_duration_s, 0),
			COALESCE(start_position_s, 0), COALESCE(end_position_s, 0), COALESCE(watched, 0)
		FROM plays ORDER BY started_at, id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var list []*viewing
	byPlay := map[int64]*viewing{}
	current := map[string]*viewing{}
	for rows.Next() {
		var id, group, started, last int64
		var account sql.NullInt64
		var source, profile, item string
		var active, measured, watched bool
		var played, paused, duration, start, end float64
		if err := rows.Scan(&id, &source, &account, &profile, &item, &group, &active, &started, &last,
			&played, &measured, &paused, &duration, &start, &end, &watched); err != nil {
			return nil, nil, err
		}
		// Without an account or item, only the stored resume group ties
		// attempts together.
		identified := account.Valid && item != ""
		key := fmt.Sprintf("group|%d", group)
		if identified {
			key = fmt.Sprintf("%s|%d|%s|%s", source, account.Int64, profile, item)
		}
		view := current[key]
		if view != nil && identified && (view.finished || view.siloDone) {
			slack := finishedSlackSeconds
			if duration > 0 {
				slack = math.Min(slack, duration*0.2)
			}
			if start <= 0 || start < view.furthest-slack {
				view = nil
			}
		}
		if view == nil {
			view = &viewing{id: id, started: started, latest: id, steps: map[int64]viewingStep{}}
			current[key] = view
			list = append(list, view)
		}
		byPlay[id] = view

		if duration > 0 && !measured {
			played = math.Min(played, duration) // wall time, which includes idling
		}
		real := active || played >= minimumPlaySeconds
		if real {
			view.attempts++
		}
		if real || !view.latestWatched {
			view.latest = id
			view.latestWatched = real
			view.lastActivity = last
		}
		view.played += played
		view.paused += paused
		view.furthest = max(view.furthest, end, start+played)
		view.siloDone = view.siloDone || watched
		if duration > 0 {
			view.percent.Float64 = math.Min(100, view.percent.Float64+played/duration*100)
			view.percent.Valid = true
		}

		// Silo calls a play completed by its position, so skipping to the end
		// completes it. Its word is only taken where the watch time or the
		// runtime is missing.
		if view.percent.Valid {
			view.finished = view.finished || view.percent.Float64 >= countedPercent || (watched && !measured)
		} else {
			view.finished = view.finished || watched
		}
		counts := view.finished || (!view.percent.Valid && view.played >= minimumPlaySeconds)
		if view.counted == 0 && counts {
			view.counted = id
		}
		view.steps[id] = viewingStep{view.percent, view.finished}
	}
	return list, byPlay, rows.Err()
}
