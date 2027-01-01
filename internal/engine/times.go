package engine

import (
	"context"
	"slices"
	"time"

	"github.com/HectorCortes/haro/internal/store"
)

type wallTime struct {
	StartedAt string   `json:"started_at,omitempty"`
	EndedAt   string   `json:"ended_at,omitempty"`
	Elapsed   *float64 `json:"elapsed_seconds,omitempty"`
}

type activityTime struct {
	Active *float64 `json:"active_seconds,omitempty"`
	Idle   *float64 `json:"idle_seconds,omitempty"`
}

type finishTime struct {
	Elapsed *float64 `json:"elapsed_seconds"`
	activityTime
	Incomplete Incomplete `json:"incomplete,omitzero"`
}

type timeInterval struct{ start, end time.Time }

type executionTiming struct {
	wallTime
	activityTime
	limit     time.Time
	starts    map[string]string
	closes    map[string]string
	uncertain int
}

// executionTime finds the shared time limit for the execution and its open
// steps. Events are replayed in recorded order, even if the clock went back.
func (e *Engine) executionTime(ctx context.Context, state *StatusView) (executionTiming, error) {
	timing := executionTiming{
		wallTime: wallTime{StartedAt: state.startedAt},
		starts:   map[string]string{},
		closes:   map[string]string{},
	}
	events, err := e.st.Events(ctx, state.ID)
	if err != nil {
		return timing, err
	}
	for _, event := range events {
		switch event.Type {
		case "attempt_started":
			delete(timing.closes, event.Step)
		case "step_completed", "step_skipped":
			timing.closes[event.Step] = event.At
			if state.Status == completed {
				timing.EndedAt = event.At
			}
		case "execution_cancelled":
			if state.Status == cancelled {
				timing.EndedAt = event.At
			}
		}
	}

	attempts, err := e.st.AttemptTimeline(ctx, state.ID)
	if err != nil {
		return timing, err
	}
	if state.Status == completed || state.Status == cancelled {
		timing.limit = parseTime(timing.EndedAt)
	} else {
		timing.limit = time.Now()
	}
	var intervals []timeInterval
	for _, a := range attempts {
		// The store orders attempts by step and number.
		if _, ok := timing.starts[a.Step]; !ok {
			timing.starts[a.Step] = a.StartedAt
		}
		if attemptProcessDied(a) {
			timing.uncertain++
			continue
		}
		end := parseTime(a.EndedAt)
		if a.Status == running {
			end = timing.limit
		}
		intervals = append(intervals, timeInterval{parseTime(a.StartedAt), end})
	}

	start := parseTime(timing.StartedAt)
	if !start.IsZero() && !timing.limit.IsZero() {
		limits := timeInterval{start, timing.limit}
		elapsed := roundedMillis(timing.limit.Sub(start))
		active := roundedMillis(activeTime(limits, intervals))
		timing.Elapsed = millisecondsAsSeconds(elapsed)
		timing.Active = millisecondsAsSeconds(active)
		timing.Idle = millisecondsAsSeconds(elapsed - active)
	}
	return timing, nil
}

func (t executionTiming) stepTime(step StepUsage) wallTime {
	result := wallTime{StartedAt: t.starts[step.ID]}
	if result.StartedAt == "" {
		return result
	}
	end := t.limit
	if done(step.Status) {
		result.EndedAt = t.closes[step.ID]
		end = parseTime(result.EndedAt)
	}
	start := parseTime(result.StartedAt)
	if !start.IsZero() && !end.IsZero() {
		result.Elapsed = millisecondsAsSeconds(roundedMillis(end.Sub(start)))
	}
	return result
}

func (e *Engine) addFinishTime(ctx context.Context, state *StatusView) error {
	if state.Status != completed {
		return nil
	}
	timing, err := e.executionTime(ctx, state)
	if err == nil && timing.Elapsed != nil {
		state.Time = &finishTime{
			Elapsed:      timing.Elapsed,
			activityTime: timing.activityTime,
			Incomplete:   Incomplete{Duration: timing.uncertain},
		}
	}
	return err
}

func attemptProcessDied(a store.Attempt) bool {
	return a.Status == interrupted && a.Message == processDied
}

func parseTime(value string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, value)
	return t
}

func roundedMillis(d time.Duration) int64 {
	return max(0, d.Round(time.Millisecond).Milliseconds())
}

func millisecondsAsSeconds(ms int64) *float64 {
	seconds := float64(ms) / 1000
	return &seconds
}

// activeTime counts the part of each interval within the execution that has
// not been counted by an earlier interval. It sorts intervals in place.
func activeTime(limits timeInterval, intervals []timeInterval) time.Duration {
	slices.SortFunc(intervals, func(a, b timeInterval) int { return a.start.Compare(b.start) })
	cursor := limits.start
	var active time.Duration
	for _, interval := range intervals {
		if interval.start.IsZero() || interval.end.IsZero() {
			continue
		}
		start := cursor
		if interval.start.After(start) {
			start = interval.start
		}
		end := interval.end
		if end.After(limits.end) {
			end = limits.end
		}
		if end.After(start) {
			active += end.Sub(start)
			cursor = end
		}
	}
	return active
}
