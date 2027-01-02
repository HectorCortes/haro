package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
)

const (
	noActivity        = "no_activity"
	silenceNoticeFile = "silent.json"
)

type SilenceView struct {
	Since   time.Time `json:"since"`
	StopsAt time.Time `json:"stops_at,omitzero"`
	Tool    string    `json:"tool,omitempty"`
	Message string    `json:"message"`
}

func silenceAt(now, since, deadline time.Time, stopAfter time.Duration, tool string) (*SilenceView, bool) {
	noticeAfter := 10 * time.Minute
	if stopAfter > 0 {
		noticeAfter = stopAfter / 2
	}
	elapsed := now.Sub(since)
	if elapsed < noticeAfter {
		return nil, false
	}
	v := &SilenceView{Since: since.UTC(), Tool: tool}
	if stopAfter > 0 && tool == "" && since.Add(stopAfter).Before(deadline) && now.Before(deadline) {
		v.StopsAt = since.Add(stopAfter).UTC()
		return v, elapsed >= stopAfter
	}
	return v, false
}

func (v *SilenceView) describe(now time.Time) string {
	elapsed := now.Sub(v.Since)
	duration := max(elapsed.Truncate(time.Second), 0).String()
	if minutes := int(elapsed / time.Minute); minutes > 0 {
		duration = fmt.Sprintf("%d minutes", minutes)
		if minutes == 1 {
			duration = "1 minute"
		}
	}
	message := "no sign of life for " + duration
	switch {
	case v.Tool != "":
		return message + " while " + v.Tool + " runs; only the step's time limit stops it"
	case !v.StopsAt.IsZero():
		return message + "; Haro stops this agent at " + v.StopsAt.Format("15:04 UTC") + " if it goes on"
	default:
		return message
	}
}

// silenceWatch is used under the same mutex as the parser. Its file lets other
// Haro processes see a notice without writing to the execution's database.
type silenceWatch struct {
	path      string
	last      time.Time
	tool      string
	published bool
}

func (w *silenceWatch) observe(at time.Time, alive bool, tool string) {
	w.tool = tool
	if alive {
		if at.After(w.last) {
			w.last = at
		}
		w.clear()
	}
}

func (w *silenceWatch) clear() {
	if w.published && (os.Remove(w.path) == nil || !exists(w.path)) {
		w.published = false
	}
}

func (w *silenceWatch) publish(v *SilenceView) {
	if w.published {
		return
	}
	v.Tool = redact.Visible(v.Tool)
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	tmp := w.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		w.published = statefile.Rename(tmp, w.path) == nil
	}
	if !w.published {
		_ = os.Remove(tmp)
	}
}

func readSilence(dir string, now time.Time) *SilenceView {
	data, err := statefile.Read(filepath.Join(dir, silenceNoticeFile))
	if err != nil {
		return nil
	}
	var v SilenceView
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	v.Message = v.describe(now)
	return &v
}

type NoActivityView struct {
	AttemptRef
	Message  string      `json:"message"`
	TookOver *AttemptRef `json:"took_over,omitempty"`
}

func stoppedForSilence(attempts []store.Attempt) []NoActivityView {
	attempts = latestRun(attempts)
	var rows []NoActivityView
	for i, a := range attempts {
		if a.Reason != noActivity {
			continue
		}
		row := NoActivityView{AttemptRef: attemptRef(a), Message: a.Message}
		if i+1 < len(attempts) {
			ref := attemptRef(attempts[i+1])
			row.TookOver = &ref
		}
		rows = append(rows, row)
	}
	return rows
}
