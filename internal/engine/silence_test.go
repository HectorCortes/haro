package engine

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestSilenceDecision(t *testing.T) {
	start := time.Date(2027, 1, 1, 10, 20, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                        string
		elapsed, stop, limit        time.Duration
		tool                        string
		notice, deadline, terminate bool
	}{
		{"before notice", 599, 1200, 3600, "", false, false, false},
		{"notice", 600, 1200, 3600, "", true, true, false},
		{"before stop", 1199, 1200, 3600, "", true, true, false},
		{"stop", 1200, 1200, 3600, "", true, true, true},
		{"tool", 1200, 1200, 3600, "Bash", true, false, false},
		{"disabled before notice", 599, 0, 3600, "", false, false, false},
		{"disabled", 1200, 0, 3600, "", true, false, false},
		{"timeout wins", 1200, 1200, 1200, "", true, false, false},
		{"half of custom stop", 2, 4, 10, "", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := start.Add(tc.elapsed * time.Second)
			v, stop := silenceAt(now, start, start.Add(tc.limit*time.Second), tc.stop*time.Second, tc.tool)
			if (v != nil) != tc.notice || stop != tc.terminate {
				t.Fatalf("notice %+v, stop %v", v, stop)
			}
			if v != nil && (!v.Since.Equal(start) || v.StopsAt.IsZero() == tc.deadline || v.Tool != tc.tool) {
				t.Fatalf("notice %+v", v)
			}
		})
	}
}

func TestSilenceDecisionUsesMonotonicTime(t *testing.T) {
	since := time.Now()
	if !strings.Contains(since.String(), " m=") {
		t.Skip("time.Now has no monotonic reading")
	}
	// Go exposes no clock-jump constructor. In a monotonic time.Time, ext
	// stores the monotonic reading. Shift it independently of wall time.
	ext, ok := reflect.TypeFor[time.Time]().FieldByName("ext")
	if !ok || ext.Type.Kind() != reflect.Int64 {
		t.Skip("time.Time monotonic layout changed")
	}
	for _, tc := range []struct {
		name      string
		wall      time.Duration
		elapsed   time.Duration
		terminate bool
	}{
		{"forward jump at notice", 25 * time.Minute, 10 * time.Minute, false},
		{"backward jump at stop", 5 * time.Minute, 20 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := since.Add(tc.wall)
			*(*int64)(unsafe.Add(unsafe.Pointer(&now), ext.Offset)) += int64(tc.elapsed - tc.wall)
			if now.Sub(since) != tc.elapsed || now.UTC().Sub(since) != tc.wall {
				t.Skip("time.Time monotonic layout changed")
			}
			v, stop := silenceAt(now, since, since.Add(time.Hour), 20*time.Minute, "")
			if v == nil || !v.StopsAt.Equal(since.Add(20*time.Minute)) || stop != tc.terminate {
				t.Fatalf("notice %+v, stop %v, want stop %v", v, stop, tc.terminate)
			}
		})
	}
}

func TestSilenceNoticeClearsOnActivity(t *testing.T) {
	dir := t.TempDir()
	w := silenceWatch{path: filepath.Join(dir, silenceNoticeFile)}
	start := time.Date(2027, 1, 1, 10, 20, 0, 0, time.UTC)
	now := start.Add(11 * time.Minute)
	deadline := start.Add(time.Hour)
	v, _ := silenceAt(now, start, deadline, 20*time.Minute, "")
	w.publish(v)
	want := "no sign of life for 11 minutes; Haro stops this agent at 10:40 UTC if it goes on"
	if got := readSilence(dir, now); got == nil || got.Message != want {
		t.Fatalf("wanted %q, got %+v", want, got)
	}
	w.observe(now, false, "")
	if readSilence(dir, now) == nil {
		t.Fatal("a retry cleared the notice")
	}
	w.observe(now, true, "Bash")
	if readSilence(dir, now) != nil {
		t.Fatal("a sign of life left the notice up")
	}
	later := now.Add(11 * time.Minute)
	v, _ = silenceAt(later, w.last, deadline, 20*time.Minute, w.tool)
	w.publish(v)
	want = "no sign of life for 11 minutes while Bash runs; only the step's time limit stops it"
	if got := readSilence(dir, later); got == nil || got.Message != want || !got.StopsAt.IsZero() {
		t.Fatalf("wanted %q without a stop, got %+v", want, got)
	}
}
