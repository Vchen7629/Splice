package pipeline

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type Publisher interface {
	Publish(subj string, data []byte) error
}

// returns a throttled progress callback that publishs ProgressMessage JSON
// to progress.{jobID}, skipping duplicate integer percents
func NewProgressReporter(pub Publisher, jobID, stage string, msg ProgressMessage, logger *slog.Logger) func(pct int) {
	lastProgress := -1

	return func(pct int) {
		if pct == lastProgress {
			return
		}

		progressMsg := msg
		progressMsg.Progress = pct

		if err := PublishProgress(pub, progressMsg); err != nil {
			logger.Error("failed to publish progress", "job_id", jobID, "stage", stage, "err", err)
			return
		}
		lastProgress = pct
	}
}

// publishes a full ProgressMessage to the progress.{JobID} topic
func PublishProgress(pub Publisher, msg ProgressMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal progress message: %w", err)
	}

	return pub.Publish(fmt.Sprintf("progress.%s", msg.JobID), data)
}

// returns a video file's duration in seconds via ffprobe
func ProbeDurationSeconds(timeout time.Duration, inputArgs ...string) (float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	baseArgs := []string{"-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0"}
	baseArgs = append(baseArgs, inputArgs...)

	out, err := exec.CommandContext(ctx, "ffprobe", baseArgs...).Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, fmt.Errorf("ffprobe timed out after %s: %w", timeout, ctxErr)
		}
		return 0, fmt.Errorf("ffprobe duration error: %w", err)
	}

	duration, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse ffprobe duration output %q: %w", out, err)
	}

	return duration, nil
}

// used for transcode/denoise/recombine processing (processing.go)
// the full pipeline for running processing with per chunk progress, starts the provided ffmpeg cmd -> parses progress -> waits for cmd to finish before returning
func RunProcessingWithProgress(ctx context.Context, cmd *exec.Cmd, processType string, totalDurationS float64, onProgress func(pct int)) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("%s ffmpeg error: %w", processType, err)
	}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	wrapFfmpegErr := func(err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%s ffmpeg timed out: %w", processType, ctxErr)
		}
		return fmt.Errorf("%s ffmpeg error: %w\n%s", processType, err, stderr.String())
	}

	if err := cmd.Start(); err != nil {
		return wrapFfmpegErr(err)
	}

	parseProgress(bufio.NewScanner(stdout), totalDurationS, onProgress)

	if err := cmd.Wait(); err != nil {
		return wrapFfmpegErr(err)
	}

	return nil
}

// reads ffmpeg's `-progress pipe:1` key=value stream, draining it until
// ffmpeg exits, and reports percent complete (capped below 100
func parseProgress(stdout *bufio.Scanner, totalDurationSeconds float64, onProgress func(pct int)) {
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
