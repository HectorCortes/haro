package engine

import (
	"testing"
	"time"
)

func TestActiveTimeUnion(t *testing.T) {
	t.Parallel()
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	intervals := []timeInterval{
		{at(11), at(14)}, // touches the earlier interval
		{at(6), at(7)},   // nested
		{at(17), at(25)}, // clipped at the end
		{at(0), at(2)},   // entirely outside
		{at(3), at(11)},  // clipped at the start
		{at(16), at(15)}, // clock moved backwards
	}
	if got := activeTime(timeInterval{at(5), at(20)}, intervals); got != 12*time.Second {
		t.Fatalf("active time = %s, want 12s", got)
	}
}
