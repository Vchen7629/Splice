//go:build unit

package recombiner

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"splice.com/go_services/internal/shared/test"
)

func TestCombineChunks(t *testing.T) {
	var AudioVideoOffset float64 = 100.10
	tempMetrics := NewMetrics(prometheus.NewRegistry())
	t.Run("manifest is sorted by chunk index regardless of map order", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/job-1") })
		chunks := map[int]string{
			2: "/fake/c.mp4",
			0: "/fake/a.mp4",
			1: "/fake/b.mp4",
		}

		_, err := CombineChunks("job-1", "", AudioVideoOffset, chunks, nil, tempMetrics)
		require.Error(t, err) // ffmpeg fails on fake paths — expected

		raw, readErr := os.ReadFile("/tmp/jobs/job-1/manifest.txt")
		require.NoError(t, readErr, "manifest.txt should exist even when ffmpeg fails")

		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		require.Len(t, lines, 3)
		assert.Equal(t, "file '/fake/a.mp4'", lines[0])
		assert.Equal(t, "file '/fake/b.mp4'", lines[1])
		assert.Equal(t, "file '/fake/c.mp4'", lines[2])
	})

	t.Run("is written to /tmp/jobs/{jobID}/manifest.txt", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/my-job") })

		_, _ = CombineChunks("my-job", "", AudioVideoOffset, map[int]string{0: "/fake/chunk.mp4"}, nil, tempMetrics)

		_, err := os.Stat("/tmp/jobs/my-job/manifest.txt")
		assert.NoError(t, err)
	})

	t.Run("empty chunks map writes an empty manifest", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/job-empty") })

		_, err := CombineChunks("job-empty", "", AudioVideoOffset, map[int]string{}, nil, tempMetrics)
		require.Error(t, err) // ffmpeg fails with no inputs — expected

		raw, readErr := os.ReadFile("/tmp/jobs/job-empty/manifest.txt")
		require.NoError(t, readErr)
		assert.Empty(t, strings.TrimSpace(string(raw)))
	})

	t.Run("single chunk produces one file entry", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/job-1") })

		_, _ = CombineChunks("job-1", "", AudioVideoOffset, map[int]string{0: "/fake/only.mp4"}, nil, tempMetrics)

		raw, err := os.ReadFile("/tmp/jobs/job-1/manifest.txt")
		require.NoError(t, err)
		assert.Equal(t, "file '/fake/only.mp4'\n", string(raw))
	})

	t.Run("a chunk that fails to probe does not block manifest write", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/job-unprobeable") })

		_, _ = CombineChunks("job-unprobeable", "", AudioVideoOffset, map[int]string{0: "/nonexistent/chunk.mp4"}, nil, tempMetrics)

		_, err := os.Stat("/tmp/jobs/job-unprobeable/manifest.txt")
		assert.NoError(t, err)
	})

	t.Run("MkdirAll failure returns wrapped error", func(t *testing.T) {
		// Block /tmp/jobs/job-1 by pre-creating it as a file.
		blockingFile := "/tmp/jobs/job-1"
		require.NoError(t, os.MkdirAll(filepath.Dir(blockingFile), 0755))
		require.NoError(t, os.WriteFile(blockingFile, []byte{}, 0644))
		t.Cleanup(func() { os.Remove(blockingFile) })

		_, err := CombineChunks("job-1", "", AudioVideoOffset, map[int]string{0: "chunk.mp4"}, nil, tempMetrics)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "create output dir error")
	})

	t.Run("manifest write failure returns wrapped error", func(t *testing.T) {
		outDir := "/tmp/jobs/job-1"
		require.NoError(t, os.MkdirAll(outDir, 0755))
		require.NoError(t, os.Chmod(outDir, 0555))
		t.Cleanup(func() {
			os.Chmod(outDir, 0755)
			os.RemoveAll(outDir)
		})

		_, err := CombineChunks("job-1", "", AudioVideoOffset, map[int]string{0: "chunk.mp4"}, nil, tempMetrics)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "write manifest error")
	})

	t.Run("ffmpeg failure returns wrapped error", func(t *testing.T) {
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/job-1") })

		_, err := CombineChunks("job-1", "", AudioVideoOffset, map[int]string{0: "/nonexistent/chunk.mp4"}, nil, tempMetrics)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "ffmpeg error")
	})

	t.Run("ffmpeg processing timeout returns context deadline exceeded", func(t *testing.T) {
		orig := recombineChunkTimeout
		recombineChunkTimeout = time.Microsecond
		t.Cleanup(func() { recombineChunkTimeout = orig })

		_, err := CombineChunks("job-1", "", AudioVideoOffset, map[int]string{0: "/nonexistent/chunk.mp4"}, nil, tempMetrics)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "timed out")
	})

	t.Run("progress reaches 100 and is monotonically non-decreasing", func(t *testing.T) {
		jobID := "job-progress"
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/" + jobID) })

		chunkDir := t.TempDir()
		chunk0 := filepath.Join(chunkDir, "chunk-0.mp4")
		chunk1 := filepath.Join(chunkDir, "chunk-1.mp4")
		test.MakeVideoChunk(t, chunk0, 3)
		test.MakeVideoChunk(t, chunk1, 3)

		var pcts []int
		onProgress := func(pct int) { pcts = append(pcts, pct) }

		_, err := CombineChunks(jobID, "", AudioVideoOffset, map[int]string{0: chunk0, 1: chunk1}, onProgress, tempMetrics)
		require.NoError(t, err)

		require.NotEmpty(t, pcts, "onProgress should have been called at least once")
		assert.True(t, sort.IntsAreSorted(pcts), "percents must be monotonically non-decreasing, got %v", pcts)
		assert.Equal(t, 100, pcts[len(pcts)-1], "final call must be exactly 100")
	})

	t.Run("progress nil onProgress does not panic and doesn't block on ffmpeg's progress pipe", func(t *testing.T) {
		jobID := "job-progress-nil"
		t.Cleanup(func() { os.RemoveAll("/tmp/jobs/" + jobID) })

		chunkDir := t.TempDir()
		chunk0 := filepath.Join(chunkDir, "chunk-0.mp4")
		test.MakeVideoChunk(t, chunk0, 1)

		_, err := CombineChunks(jobID, "", AudioVideoOffset, map[int]string{0: chunk0}, nil, tempMetrics)

		require.NoError(t, err)
	})
}
