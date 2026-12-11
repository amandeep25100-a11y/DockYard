package worker

import (
	"testing"

	"github.com/dockyard/dockyard/internal/config"
)

func pressureWorker(t *testing.T) *Worker {
	t.Helper()
	return New(&config.Config{
		BuildRoot:           t.TempDir(),
		DiskWarnPercent:     85,
		DiskCriticalPercent: 95,
	}, nil, nil, nil)
}

func TestPressureClassification(t *testing.T) {
	w := pressureWorker(t)
	cases := []struct {
		percent float64
		want    string
	}{
		{0, diskOK},
		{84.9, diskOK},
		{85, diskWarning},
		{94.9, diskWarning},
		{95, diskCritical},
		{100, diskCritical},
	}
	for _, c := range cases {
		got := w.pressure(diskReading{Percent: c.percent})
		if got.State != c.want {
			t.Fatalf("%.1f%% classified as %q, want %q", c.percent, got.State, c.want)
		}
	}
}

func TestUnavailableMeasurementIsNotCritical(t *testing.T) {
	w := pressureWorker(t)
	got := w.pressure(diskReading{State: diskUnavailable, Err: "statfs failed"})
	if got.State != diskUnavailable {
		t.Fatalf("unavailable measurement became %q; it must not block builds", got.State)
	}
}

func TestReadDiskReportsRealNumbers(t *testing.T) {
	r := readDisk(t.TempDir())
	if r.State == diskUnavailable {
		t.Skipf("filesystem measurement unavailable here: %s", r.Err)
	}
	if r.Total <= 0 || r.Free < 0 || r.Free > r.Total {
		t.Fatalf("implausible reading: total=%d free=%d", r.Total, r.Free)
	}
	if r.Percent < 0 || r.Percent > 100 {
		t.Fatalf("used percent out of range: %.2f", r.Percent)
	}
}
