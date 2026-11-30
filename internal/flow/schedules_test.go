package flow

import (
	"testing"
	"time"
)

func TestCron(t *testing.T) {
	for every, want := range map[time.Duration]string{
		10 * time.Minute: "CRON_TZ=UTC 0 */10 * * * *", 7 * time.Minute: "CRON_TZ=UTC 0 */6 * * * *",
		90 * time.Minute: "CRON_TZ=UTC 0 0 */1 * * *", 6 * time.Hour: "CRON_TZ=UTC 0 0 */6 * * *", 24 * time.Hour: "CRON_TZ=UTC 0 0 0 * * *",
	} {
		if got, _ := Cron(every); got != want {
			t.Errorf("Cron(%s) = %q, want %q", every, got, want)
		}
	}
	at := time.Date(2026, 1, 1, 10, 7, 0, 0, time.UTC)
	if n := NextTick(15*time.Minute, at); !n.Equal(time.Date(2026, 1, 1, 10, 15, 0, 0, time.UTC)) {
		t.Errorf("next tick %s", n)
	}
}
