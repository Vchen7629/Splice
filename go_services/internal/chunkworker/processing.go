package chunkworker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"splice.com/go_services/internal/shared/pipeline"
	"splice.com/go_services/internal/shared/storage"
)

var (
	downloadTimeout      = 30 * time.Second
	probeDurationTimeout = 15 * time.Second
	transcodeVideoCmd    = transcodeCmd
	denoiseVideoCmd      = denoiseCmd
)

// process a video chunk from nats msg. Fetches the chunk -> transcods it. returns the outputPath and the error
func processChunk(payload pipeline.VideoChunkMessage, onProgress func(pct int), m *metrics) (string, error) {
	chunkName := fmt.Sprintf("%s-%d", payload.JobID, payload.ChunkIndex)
	var processType = payload.Operation

	switch processType {
	case "transcode":
	case "denoise":
		switch payload.DenoiseQuality {
		case "light", "medium":
		default:
			return "", fmt.Errorf("unsupported quality selected: %s", payload.DenoiseQuality)
		}
	default:
		return "", fmt.Errorf("unsupported chunk operation: %s", processType)
	}

	if err := storage.CheckExists(payload.StorageURL, downloadTimeout); err != nil {
		return "", err
	}

	fetchArgs := []string{"-rw_timeout", videoFetchTimeout, "-reconnect", "1", "-reconnect_on_network_error", "1", "-reconnect_on_http_error", "5xx", "-reconnect_delay_max", "10", "-protocol_whitelist", "http,https,tcp,tls", "-f", "matroska", "-i", payload.StorageURL}
	duration, err := pipeline.ProbeDurationSeconds(probeDurationTimeout, fetchArgs...)
	if err != nil {
		duration = 0
	}

	outDir := "/tmp/" + processType + "/temp-processed-" + chunkName
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("create output %s dir error: %w", processType, err)
	}
	// output must always be mp4 since always re-encoded to h264. named from chunkName rather than the
	// input url since the url contains the user-supplied filename, which can exceed NAME_MAX once escaped
	outputPath := filepath.Join(outDir, chunkName+".mp4")

	ctx, cancel := context.WithTimeout(context.Background(), ffmpegTimeout)
	defer cancel()

	if processType == "transcode" {
		cmd := transcodeVideoCmd(ctx, payload.StorageURL, payload.TargetResolution, outputPath)

		st := time.Now()
		if err := pipeline.RunProcessingWithProgress(ctx, cmd, "transcode", duration, onProgress); err != nil {
			m.transcodeCount.WithLabelValues("failure").Inc()
			return "", err
		}

		m.transcodeLatency.Observe(time.Since(st).Seconds())
		m.transcodeCount.WithLabelValues("success").Inc()
		return outputPath, nil
	}

	cmd, err := denoiseVideoCmd(ctx, payload.StorageURL, payload.DenoiseQuality, outputPath)
	if err != nil {
		m.denoiseCount.WithLabelValues("failure").Inc()
		return "", err
	}

	sd := time.Now()
	if err := pipeline.RunProcessingWithProgress(ctx, cmd, "denoise", duration, onProgress); err != nil {
		m.denoiseCount.WithLabelValues("failure").Inc()
		return "", err
	}
	m.denoiseLatency.Observe(time.Since(sd).Seconds())
	m.denoiseCount.WithLabelValues("success").Inc()

	return outputPath, nil
}

var ffmpegTimeout = 2 * time.Hour                                                     // TODO: in the future scale timeout with input video size via ffprobe
var videoFetchTimeout = strconv.FormatInt(int64(30*time.Second/time.Microsecond), 10) // 30s download timeout

// builds the ffmpeg command flags required for transcoding
func transcodeCmd(ctx context.Context, filePath, target_resolution, outputPath string) *exec.Cmd {
	height := strings.TrimSuffix(target_resolution, "p")

	return exec.CommandContext(
		ctx,
		"ffmpeg", "-xerror",
		"-rw_timeout", videoFetchTimeout, "-reconnect", "1", "-reconnect_on_network_error", "1", "-reconnect_on_http_error", "5xx", "-reconnect_delay_max", "10",
		"-protocol_whitelist", "http,https,tcp,tls", "-f", "matroska", "-i", filePath,
		"-vf", fmt.Sprintf("scale=-2:%s:flags=lanczos", height),
		"-c:v", "libx264",
		"-an", "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-video_track_timescale", "90000",
		"-nostats", "-progress", "pipe:1",
		"-y", outputPath,
	)
}

// builds the ffmpeg command flags required for denoising
func denoiseCmd(ctx context.Context, filePath, denoiseQuality, outputPath string) (*exec.Cmd, error) {
	var filterStrength string
	switch denoiseQuality {
	case "light":
		filterStrength = "hqdn3d=luma_spatial=4.0:chroma_spatial=3.0:luma_tmp=6.0:chroma_tmp=4.5"
	case "medium":
		filterStrength = "hqdn3d=luma_spatial=8.0:chroma_spatial=6.0:luma_tmp=12.0:chroma_tmp=9.0"
	// in the future add strong filter option that uses nlmeans (potentially with gpu version instead of on cpu)
	default:
		return nil, fmt.Errorf("unsupported quality selected: %s", denoiseQuality)
	}

	cmd := exec.CommandContext(
		ctx,
		"ffmpeg", "-xerror",
		"-rw_timeout", videoFetchTimeout, "-reconnect", "1", "-reconnect_on_network_error", "1", "-reconnect_on_http_error", "5xx", "-reconnect_delay_max", "10",
		"-protocol_whitelist", "http,https,tcp,tls", "-f", "matroska", "-i", filePath,
		"-vf", filterStrength+",crop=trunc(iw/2)*2:trunc(ih/2)*2",
		"-c:v", "libx264",
		"-crf", "18",
		"-an", "-fps_mode", "passthrough", "-pix_fmt", "yuv420p", "-video_track_timescale", "90000",
		"-nostats", "-progress", "pipe:1",
		"-y", outputPath,
	)

	return cmd, nil
}
