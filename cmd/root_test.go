package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSchedulerAcceptsV1Specs(t *testing.T) {
	now := time.Date(2026, 12, 21, 13, 7, 11, 0, time.Local)
	tests := []struct {
		spec string
		next time.Time
	}{
		// seconds first, as in robfig/cron v1
		{"0 0 4 * * *", time.Date(2026, 12, 22, 4, 0, 0, 0, time.Local)},
		{"*/30 * * * * *", time.Date(2026, 12, 21, 13, 7, 30, 0, time.Local)},
		// five fields are seconds..month, day-of-week optional
		{"0 */5 * * *", time.Date(2026, 12, 21, 13, 10, 0, 0, time.Local)},
		// descriptors, including what --interval turns into
		{"@every 300s", now.Add(300 * time.Second)},
		{"@daily", time.Date(2026, 12, 22, 0, 0, 0, 0, time.Local)},
	}
	for _, tt := range tests {
		t.Run(tt.spec, func(t *testing.T) {
			scheduler := newScheduler()
			_, err := scheduler.AddFunc(tt.spec, func() {})
			require.NoError(t, err)
			assert.Equal(t, tt.next, scheduler.Entries()[0].Schedule.Next(now))
		})
	}
}

func TestNewSchedulerRejectsInvalidSpecs(t *testing.T) {
	for _, spec := range []string{"bad spec", "* * * *"} {
		_, err := newScheduler().AddFunc(spec, func() {})
		assert.Error(t, err, spec)
	}
}

func TestNewSchedulerRecoversFromPanics(t *testing.T) {
	scheduler := newScheduler()
	done := make(chan struct{})
	_, err := scheduler.AddFunc("@every 1s", func() {
		defer close(done)
		panic("boom")
	})
	require.NoError(t, err)
	scheduler.Start()
	defer scheduler.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduled job did not run")
	}
}
