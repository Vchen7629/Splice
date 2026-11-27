package pipeline

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

type Publisher interface {
	Publish(subj string, data []byte) error
}

// returns a throttled progress callback that publishs ProgressMessage JSON
// to progress.{jobID}, skipping duplicate integer percents
func NewProgressReporter(pub Publisher, jobID, stage string, logger *slog.Logger) func(pct int) {
	lastProgress := -1

	return func(pct int) {
		if pct == lastProgress {
			return
		}

		data, err := json.Marshal(ProgressMessage{
			JobID:    jobID,
			Stage:    stage,
			Progress: pct,
		})
		if err != nil {
			logger.Error("failed to marshal progress message", "job_id", jobID, "stage", stage, "err", err)
			return
		}

		err = pub.Publish(fmt.Sprintf("progress.%s", jobID), data)
		if err != nil {
			logger.Error("failed to publish progress message", "job_id", jobID, "stage", stage, "err", err)
			return
		}
		lastProgress = pct
	}
}


// reads ffmpeg's `-progress pipe:1` key=value stream, draining it until
// ffmpeg exits, and reports percent complete (capped below 100
func ParseProgress(stdout *bufio.Scanner, totalDurationSeconds float64, onProgress func(pct int)) {
	lastPct := -1
	for stdout.Scan() {
		outTimeMs, ok := strings.CutPrefix(stdout.Text(), "out_time_ms=")
		if !ok || onProgress == nil || totalDurationSeconds <= 0 {
			continue
		}

		// ffmpeg's out_time_ms field is actually microseconds
		outTimeUs, err := strconv.ParseInt(outTimeMs, 10, 64)
		if err != nil {
			continue
		}

		pct := min(int(float64(outTimeUs)/1_000_000.0/totalDurationSeconds*100), 99)
		if pct != lastPct {
			lastPct = pct
			onProgress(pct)
		}
	}
}