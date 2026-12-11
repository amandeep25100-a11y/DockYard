package worker

import (
	"context"
	"syscall"
)

// Disk pressure is measured, not assumed. The worker reads the filesystem that
// holds the build root, because that is where checkouts and build layers land.
//
// The measurement is host-wide: Dockyard does not know how much of the disk
// other software uses, and it does not pretend to.

const (
	diskOK          = "ok"
	diskWarning     = "warning"
	diskCritical    = "critical"
	diskUnavailable = "unavailable"
)

type diskReading struct {
	State   string
	Percent float64
	Free    int64
	Total   int64
	Path    string
	Err     string
}

func readDisk(path string) diskReading {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return diskReading{State: diskUnavailable, Path: path, Err: err.Error()}
	}
	total := int64(fs.Blocks) * int64(fs.Bsize)
	free := int64(fs.Bavail) * int64(fs.Bsize)
	if total <= 0 {
		return diskReading{State: diskUnavailable, Path: path, Err: "filesystem reports no capacity"}
	}
	used := total - free
	return diskReading{
		Percent: float64(used) / float64(total) * 100,
		Free:    free,
		Total:   total,
		Path:    path,
	}
}

// pressure classifies a reading against the configured thresholds.
func (w *Worker) pressure(r diskReading) diskReading {
	if r.State == diskUnavailable {
		return r
	}
	switch {
	case r.Percent >= float64(w.cfg.DiskCriticalPercent):
		r.State = diskCritical
	case r.Percent >= float64(w.cfg.DiskWarnPercent):
		r.State = diskWarning
	default:
		r.State = diskOK
	}
	return r
}

// diskPressure reads the build filesystem. If the build root is not readable it
// falls back to "/" and, if that also fails, reports unavailable rather than
// blocking builds on a measurement it could not take.
func (w *Worker) diskPressure() diskReading {
	r := readDisk(w.cfg.BuildRoot)
	if r.State == diskUnavailable {
		r = readDisk("/")
	}
	return w.pressure(r)
}

// noteDiskPressure records the condition once and logs only on a state change,
// so a full disk does not produce a log line every second.
func (w *Worker) noteDiskPressure(ctx context.Context, r diskReading) {
	w.mu.Lock()
	changed := w.lastDiskState != r.State
	w.lastDiskState = r.State
	w.mu.Unlock()
	if r.State == diskOK || r.State == diskUnavailable {
		_ = w.st.ResolveDrift(ctx, "disk_pressure", "build-root")
		return
	}
	_ = w.st.InsertDrift(ctx, "disk_pressure", "build-root", map[string]any{
		"state":            r.State,
		"used_percent":     r.Percent,
		"free_bytes":       r.Free,
		"total_bytes":      r.Total,
		"path":             r.Path,
		"warn_percent":     w.cfg.DiskWarnPercent,
		"critical_percent": w.cfg.DiskCriticalPercent,
	})
	if changed {
		w.log.Warn("disk pressure", "state", r.State, "used_percent", r.Percent,
			"free_bytes", r.Free, "path", r.Path)
	}
}
