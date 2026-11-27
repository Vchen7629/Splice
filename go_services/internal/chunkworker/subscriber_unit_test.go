//go:build unit

package chunkworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"splice.com/go_services/internal/shared/pipeline"
	"splice.com/go_services/internal/shared/test"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validPayload(t *testing.T, jobID string) []byte {
	t.Helper()
	data, err := json.Marshal(pipeline.VideoChunkMessage{
		ChunkRef:         pipeline.ChunkRef{JobID: jobID, ChunkIndex: 0},
		StorageURL:       "http://localhost:1/job-1/chunk.mp4",
		TargetResolution: "720p",
		Operation:        "transcode",
	})
	require.NoError(t, err)
	return data
}

func TestConsumeVideoChunkU(t *testing.T) {
	tempMetrics := NewMetrics(prometheus.NewRegistry())
	t.Run("successful chunk processing writes the processed kv key", func(t *testing.T) {
		const jobID = "job-abc"
		const chunkIndex = 2
		chunkName := fmt.Sprintf("%s-%d", jobID, chunkIndex)

		t.Cleanup(func() {
			processChunkFn = processChunk
			os.RemoveAll("/tmp/transcode/temp-processed-" + chunkName)
			os.RemoveAll("/tmp/denoise/temp-processed-" + chunkName)
		})

		storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("fake source video"))
			}
		}))
		t.Cleanup(storageSrv.Close)

		processChunkFn = func(pipeline.VideoChunkMessage, func(int), *metrics) (string, error) {
			outDir := "/tmp/transcode/temp-processed-" + chunkName
			if err := os.MkdirAll(outDir, 0755); err != nil {
				return "", err
			}
			outputPath := filepath.Join(outDir, "chunk.mp4")
			if err := os.WriteFile(outputPath, []byte("fake transcoded output"), 0644); err != nil {
				return "", err
			}
			return outputPath, nil
		}

		payload, err := json.Marshal(pipeline.VideoChunkMessage{
			ChunkRef:         pipeline.ChunkRef{JobID: jobID, ChunkIndex: chunkIndex},
			TotalChunks:      1,
			StorageURL:       storageSrv.URL + "/chunk.mp4",
			TargetResolution: "480p",
			Operation:        "transcode",
		})
		require.NoError(t, err)

		msg := &test.MockMsg{Payload: payload}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		processedKV := &test.MockKV{}
		drainer := &test.MockDrainer{}

		_, err = ConsumeVideoChunk(
			storageSrv.URL, drainer, js, processedKV, &test.MockKV{}, &test.MockKV{},
			30*time.Second, test.SilentLogger(), tempMetrics,
		)
		require.NoError(t, err)

		assert.True(t, msg.AckCalled, "expected successful processing to ack the message")
		assert.False(t, msg.NakCalled, "expected successful processing not to nak the message")
		assert.Equal(t, fmt.Sprintf("%s.%d", jobID, chunkIndex), processedKV.PutKey)

		assert.Equal(t, "progress."+jobID, drainer.PublishSubj)
		var progress pipeline.ProgressMessage
		require.NoError(t, json.Unmarshal(drainer.PublishData, &progress))
		assert.Equal(t, pipeline.ProgressMessage{
			JobID: jobID, Stage: "chunk-worker", Progress: 100,
			ChunkIndex: chunkIndex, TotalChunks: 1, MinProgress: 100,
		}, progress, "chunk reports 100 after upload and chunk-complete publish")
	})

	// failure tests

	t.Run("fetch failure should nak", func(t *testing.T) {
		msg := &test.MockMsg{Payload: validPayload(t, "job-1")}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}

		_, err := ConsumeVideoChunk("http://storage", nil, js, &test.MockKV{}, &test.MockKV{}, &test.MockKV{}, 30*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.NakCalled)
	})

	t.Run("fetch 404 marks job FAILED and terminates", func(t *testing.T) {
		payload, err := json.Marshal(pipeline.VideoChunkMessage{
			ChunkRef:         pipeline.ChunkRef{JobID: "job-1", ChunkIndex: 0},
			StorageURL:       test.NotFoundStorageURL(t) + "/job-1/chunk.mp4",
			TargetResolution: "720p",
			Operation:        "transcode",
		})
		require.NoError(t, err)
		msg := &test.MockMsg{Payload: payload}
		js := &test.MockJS{JStream: &test.MockStream{Cons: &test.MockConsumerWithMsg{Msg: msg}}}
		// already at this stage, so the PROCESSING advance is a no-op and the FAILED write lands in UpdateValue
		milestoneKV := &test.MockKV{
			GetFound: true, GetEntryRevision: 1,
			GetValue: []byte(`{"state":"PROCESSING","stage":"chunk-worker"}`),
		}

		_, err = ConsumeVideoChunk("http://storage", nil, js, &test.MockKV{}, milestoneKV, &test.MockKV{}, 30*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.TermCalled)
		assert.False(t, msg.NakCalled)
		assert.Contains(t, string(milestoneKV.UpdateValue), `"state":"FAILED"`)
	})

	// idempotency test cases

	t.Run("already processed chunk acks and skips processing", func(t *testing.T) {
		msg := &test.MockMsg{Payload: validPayload(t, "job-1")}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		kv := &test.MockKV{GetFound: true}

		_, err := ConsumeVideoChunk("http://storage", nil, js, kv, &test.MockKV{}, &test.MockKV{}, 30*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.AckCalled)
		assert.False(t, msg.NakCalled)
		assert.Empty(t, kv.PutKey)
	})

	t.Run("processed kv check error naks", func(t *testing.T) {
		msg := &test.MockMsg{Payload: validPayload(t, "job-1")}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		processedKV := &test.MockKV{GetErr: errors.New("kv unavailable")}

		_, err := ConsumeVideoChunk("http://storage", nil, js, processedKV, &test.MockKV{}, &test.MockKV{}, 30*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.NakCalled)
	})

	t.Run("does not write kv when chunk fetch fails", func(t *testing.T) {
		payload, err := json.Marshal(pipeline.VideoChunkMessage{
			ChunkRef:         pipeline.ChunkRef{JobID: "job-abc", ChunkIndex: 2},
			StorageURL:       "http://localhost:1/job-abc/chunk.mp4",
			TargetResolution: "480p",
			Operation:        "transcode",
		})
		require.NoError(t, err)

		msg := &test.MockMsg{Payload: payload}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		kv := &test.MockKV{}

		_, _ = ConsumeVideoChunk("http://localhost:1", nil, js, kv, &test.MockKV{}, &test.MockKV{}, 30*time.Second, test.SilentLogger(), tempMetrics)

		assert.Empty(t, kv.PutKey, "kv.Put should not be called when processing fails")
	})

	// cancelled test cases

	t.Run("cancelled job terminates message and does no other work", func(t *testing.T) {
		msg := &test.MockMsg{Payload: validPayload(t, "job-1")}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		processedKV := &test.MockKV{}
		jobMilestoneKV := &test.MockKV{
			GetFound: true,
			GetValue: []byte(`{"state":"CANCELLED","stage":"chunk-worker"}`),
		}
		claimKV := &test.MockKV{}

		_, err := ConsumeVideoChunk("http://storage", nil, js, processedKV, jobMilestoneKV, claimKV, 15*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.TermCalled)
		assert.False(t, msg.AckCalled)
		assert.False(t, msg.NakCalled)
		assert.Empty(t, processedKV.PutKey, "cancelled gate should bail before dedupe/combine work")
		assert.Empty(t, claimKV.CreateKey, "cancelled gate should never claim the chunk")
	})

	t.Run("failing to terminate a msg on cancelled job is logged not naked", func(t *testing.T) {
		msg := &test.MockMsg{Payload: validPayload(t, "job-1"), TermErr: errors.New("term failed")}
		consumer := &test.MockConsumerWithMsg{Msg: msg}
		js := &test.MockJS{JStream: &test.MockStream{Cons: consumer}}
		jobMilestoneKV := &test.MockKV{
			GetFound: true,
			GetValue: []byte(`{"state":"CANCELLED","stage":"chunk-worker"}`),
		}

		_, err := ConsumeVideoChunk("http://storage", nil, js, &test.MockKV{}, jobMilestoneKV, &test.MockKV{}, 15*time.Second, test.SilentLogger(), tempMetrics)

		require.NoError(t, err)
		assert.True(t, msg.TermCalled)
		assert.False(t, msg.NakCalled)
	})
}

func TestCleanupTempFolders(t *testing.T) {
	t.Cleanup(func() { removeAll = os.RemoveAll })

	tests := []struct {
		name       string
		failOnCall int
	}{
		{"transcode dir removal error still removes denoise dir", 1},
		{"denoise dir removal error is logged and returns", 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			removeAll = func(path string) error {
				paths = append(paths, path)
				if len(paths) == tc.failOnCall {
					return errors.New("remove failed")
				}
				return nil
			}

			cleanupTempFolders("job-cleanup-0", test.SilentLogger())

			assert.Equal(t, []string{
				"/tmp/transcode/temp-processed-job-cleanup-0",
				"/tmp/denoise/temp-processed-job-cleanup-0",
			}, paths)
		})
	}
}
