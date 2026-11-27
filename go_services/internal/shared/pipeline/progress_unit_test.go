//go:build unit

package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"splice.com/go_services/internal/shared/pipeline"
	"splice.com/go_services/internal/shared/test"
)

type mockPublisher struct {
	calls  [][]byte
	failOn map[int]bool
}

func (m *mockPublisher) Publish(subj string, data []byte) error {
	m.calls = append(m.calls, data)
	if m.failOn[len(m.calls)] {
		return errors.New("publish failed")
	}
	return nil
}

func TestNewProgressReporter(t *testing.T) {
	msg := pipeline.ProgressMessage{JobID: "job-1", Stage: "transcode"}
	t.Run("publishes progress with job id and stage", func(t *testing.T) {
		pub := &mockPublisher{}
		reporter := pipeline.NewProgressReporter(pub, msg, test.SilentLogger())

		reporter(10)

		require.Len(t, pub.calls, 1)
		var msg pipeline.ProgressMessage
		require.NoError(t, json.Unmarshal(pub.calls[0], &msg))
		assert.Equal(t, pipeline.ProgressMessage{JobID: "job-1", Stage: "transcode", Progress: 10}, msg)
	})

	t.Run("skips repeated identical percentages", func(t *testing.T) {
		pub := &mockPublisher{}
		reporter := pipeline.NewProgressReporter(pub, msg, test.SilentLogger())

		reporter(10)
		reporter(10)

		assert.Len(t, pub.calls, 1)
	})

	t.Run("publishes again once percentage changes", func(t *testing.T) {
		pub := &mockPublisher{}
		reporter := pipeline.NewProgressReporter(pub, msg, test.SilentLogger())

		reporter(10)
		reporter(20)

		assert.Len(t, pub.calls, 2)
	})

	t.Run("retries percentage whose publish failed instead of treating it as sent", func(t *testing.T) {
		pub := &mockPublisher{failOn: map[int]bool{1: true}}
		reporter := pipeline.NewProgressReporter(pub, msg, test.SilentLogger())

		reporter(30) // publish fails, no consumer recieves it
		reporter(30) // must retry rather than being skipped as duplicate

		assert.Len(t, pub.calls, 2)
	})
}

func TestProbeDurationSeconds(t *testing.T) {
	timeout := 10 * time.Second
	t.Run("returns video duration", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "chunk.mp4")
		test.MakeVideoChunk(t, path, 2)

		duration, err := pipeline.ProbeDurationSeconds(timeout, path)

		require.NoError(t, err)
		assert.InDelta(t, 2.0, duration, 0.2)
	})

	t.Run("nonexistent file returns wrapped error", func(t *testing.T) {
		_, err := pipeline.ProbeDurationSeconds(timeout, "/idk")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "ffprobe duration error")
	})

	t.Run("ffprobe processing timeout returns context deadline exceeded", func(t *testing.T) {
		probeDurationTimeout := time.Microsecond

		_, err := pipeline.ProbeDurationSeconds(probeDurationTimeout, "/idk")

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "timed out")
	})
}
