//go:build unit

package chunkworker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"splice.com/go_services/internal/shared/pipeline"
	"splice.com/go_services/internal/shared/storage"
	"splice.com/go_services/internal/shared/test"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func videoHeight(t *testing.T, path string) int {
	t.Helper()
	out, err := exec.Command(
		"ffprobe",
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=height",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	).Output()
	require.NoError(t, err, "ffprobe failed on %s", path)
	height, err := strconv.Atoi(strings.TrimSpace(string(out)))
	require.NoError(t, err, "unexpected ffprobe output: %q", string(out))

	return height
}

// creates a temp dir for chunks
func chunkOutDir(t *testing.T, operation, jobID string) string {
	t.Helper()
	dir := filepath.Join("/tmp", operation, "temp-processed-"+jobID+"-0")
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func assertCounts(t *testing.T, m *metrics, operation string, success, failure float64) {
	t.Helper()
	counter := map[string]*prometheus.CounterVec{"transcode": m.transcodeCount, "denoise": m.denoiseCount}[operation]
	assert.Equal(t, success, testutil.ToFloat64(counter.WithLabelValues("success")))
	assert.Equal(t, failure, testutil.ToFloat64(counter.WithLabelValues("failure")))
}

func TestProcessChunk(t *testing.T) {
	emptyMetrics := NewMetrics(prometheus.NewRegistry())
	t.Run("unknown chunk operation returns error", func(t *testing.T) {
		_, err := processChunk(pipeline.VideoChunkMessage{Operation: "Unknown"}, nil, emptyMetrics)
		assert.EqualError(t, err, "unsupported chunk operation: Unknown")
	})

	t.Run("unknown denoise quality returns error", func(t *testing.T) {
		_, err := processChunk(pipeline.VideoChunkMessage{Operation: "denoise", DenoiseQuality: "idk"}, nil, emptyMetrics)
		assert.EqualError(t, err, "unsupported quality selected: idk")
	})

	t.Run("missing chunk in storage returns ErrNotFound", func(t *testing.T) {
		_, err := processChunk(pipeline.VideoChunkMessage{
			JobID: "job-404", Operation: "transcode", StorageURL: test.NotFoundStorageURL(t) + "/job-404/video_chunk_0000.mkv",
		}, nil, emptyMetrics)
		assert.ErrorIs(t, err, storage.ErrNotFound)
	})

	baseURL := test.ServeTestChunks(t, 1)

	for _, op := range []string{"transcode", "denoise"} {
		t.Run(op+" succeeds and reports progress below 100", func(t *testing.T) {
			outDir := chunkOutDir(t, op, "job-ok")
			m := NewMetrics(prometheus.NewRegistry())
			var progress []int

			outputPath, err := processChunk(pipeline.VideoChunkMessage{
				JobID: "job-ok", Operation: op, DenoiseQuality: "light", TargetResolution: "720p", StorageURL: baseURL + "/chunk.mkv",
			}, func(pct int) { progress = append(progress, pct) }, m)

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(outDir, "job-ok-0.mp4"), outputPath)
			assertCounts(t, m, op, 1, 0)
			require.NotEmpty(t, progress)
			assert.IsNonDecreasing(t, progress)
			assert.Less(t, progress[len(progress)-1], 100) // publisher sends 100
		})

		t.Run(op+" non-video input returns ffmpeg error", func(t *testing.T) {
			chunkOutDir(t, op, "job-garbage")
			m := NewMetrics(prometheus.NewRegistry())

			_, err := processChunk(pipeline.VideoChunkMessage{
				JobID: "job-garbage", Operation: op, DenoiseQuality: "light", TargetResolution: "720p", StorageURL: baseURL + "/garbage.mkv",
			}, nil, m)

			assert.ErrorContains(t, err, "ffmpeg error")
			assertCounts(t, m, op, 0, 1)
		})
	}

	t.Run("ffmpeg timeout returns context deadline exceeded", func(t *testing.T) {
		chunkOutDir(t, "transcode", "job-timeout")
		orig := ffmpegTimeout
		ffmpegTimeout = time.Microsecond
		t.Cleanup(func() { ffmpegTimeout = orig })

		_, err := processChunk(pipeline.VideoChunkMessage{
			JobID: "job-timeout", Operation: "transcode", TargetResolution: "720p", StorageURL: baseURL + "/chunk.mkv",
		}, nil, emptyMetrics)

		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("transcodes to target resolution", func(t *testing.T) {
		chunkOutDir(t, "transcode", "job-1080p")

		outputPath, err := processChunk(pipeline.VideoChunkMessage{
			JobID: "job-1070p", Operation: "transcode", TargetResolution: "1080p", StorageURL: baseURL + "/chunk.mkv",
		}, nil, emptyMetrics)

		require.NoError(t, err)
		assert.Equal(t, 1080, videoHeight(t, outputPath))
	})
}
