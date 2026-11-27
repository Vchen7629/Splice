package chunkworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"splice.com/go_services/internal/shared/msgbus"
	"splice.com/go_services/internal/shared/pipeline"
	"splice.com/go_services/internal/shared/storage"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	subSubject    = "jobs.video.chunks"
	uploadTimeout = 30 * time.Second
	stage         = "chunk-worker"
)

var (
	removeAll      = os.RemoveAll
	processChunkFn = processChunk
)

// consume video chunk from nats jetstream and process it
func ConsumeVideoChunk(
	baseStorageURL string, nc pipeline.Publisher,
	js jetstream.JetStream, processedKV, jobMilestoneKV, claimKV jetstream.KeyValue,
	ackWait time.Duration, logger *slog.Logger, m *metrics,
) (jetstream.ConsumeContext, error) {
	return msgbus.ConsumeDurable(js, msgbus.ConsumerConfig{
		Subject: subSubject, ServiceName: stage, AckWait: ackWait, MaxAckPending: 10,
	}, func(msg jetstream.Msg) {
		payload, ok := msgbus.Decode[pipeline.VideoChunkMessage](msg, logger)
		if !ok {
			return
		}

		processed, err := msgbus.IsProcessed(processedKV, payload.ChunkKVKey())
		if err != nil {
			logger.Error("failed to check chunk processed", "err", err)
			msgbus.NakWithErrHandling(logger, msg)
			return
		}
		if processed {
			logger.Debug("message already processed, skipping")
			msgbus.AckWithErrHandling(logger, msg)
			return
		}

		if _, stopJob := pipeline.TerminateIfCancelled(jobMilestoneKV, msg, payload.JobID, logger); stopJob {
			return
		}

		onProgress := pipeline.NewProgressReporter(nc, pipeline.ProgressMessage{
			JobID: payload.JobID, Stage: stage, ChunkIndex: payload.ChunkIndex, TotalChunks: payload.TotalChunks,
		}, logger)

		claimed, err := msgbus.ClaimAndRun(claimKV, payload.JobID, payload.ChunkIndex, logger, func() bool {
			chunkName := fmt.Sprintf("%s-%d", payload.JobID, payload.ChunkIndex)
			defer cleanupTempFolders(chunkName, logger)

			if shouldCancel, stopJob := pipeline.TerminateIfCancelled(jobMilestoneKV, msg, payload.JobID, logger); stopJob {
				return shouldCancel
			}

			err := pipeline.AdvanceMilestone(jobMilestoneKV, payload.JobID, pipeline.JobStatus{State: "PROCESSING", Stage: stage})
			if err != nil {
				logger.Error("failed to update job-milestones stage", "job_id", payload.JobID, "err", err)
				msgbus.NakWithErrHandling(logger, msg)
				return false
			}

			outputPath, err := processChunkFn(payload, onProgress, m)
			if errors.Is(err, storage.ErrNotFound) {
				if failErr := pipeline.AdvanceMilestone(jobMilestoneKV, payload.JobID, pipeline.JobStatus{
					State: pipeline.StateFailed,
					Stage: stage,
					Error: fmt.Sprintf("unprocessed chunk missing from storage (likely expired): %v", err),
				}); failErr != nil {
					logger.Error("failed to mark job FAILED", "job_id", payload.JobID, "err", failErr)
					msgbus.NakWithErrHandling(logger, msg)
					return false // releases claim so the retry can try marking FAILED again
				}
				if err := msg.Term(); err != nil {
					logger.Error("failed to terminate jetstream msg", "job_id", payload.JobID, "err", err)
				}
				return true // no retry
			}
			if err != nil {
				logger.Error("error processing chunk", "err", err)
				msgbus.NakWithErrHandling(logger, msg)
				return false
			}

			if shouldCancel, stopJob := pipeline.TerminateIfCancelled(jobMilestoneKV, msg, payload.JobID, logger); stopJob {
				return shouldCancel
			}

			outFileName := filepath.Base(outputPath)
			storageURL := fmt.Sprintf("%s/%s/processed/%s", baseStorageURL, payload.JobID, outFileName)

			if err := storage.UploadFile(context.Background(), storageURL, outputPath, storage.TempStorageTTL, uploadTimeout); err != nil {
				logger.Error(
					"error saving transcoded video chunk to seaweedfs storage",
					"job_id", payload.JobID,
					"file_path", outputPath,
					"err", err,
				)
				msgbus.NakWithErrHandling(logger, msg)
				return false
			}

			if shouldCancel, stopJob := pipeline.TerminateIfCancelled(jobMilestoneKV, msg, payload.JobID, logger); stopJob {
				return shouldCancel
			}

			if err := publishJetstreamProcessedMsg(nc, js, processedKV, payload, storageURL, logger); err != nil {
				msgbus.NakWithErrHandling(logger, msg)
				return false
			}
			msgbus.AckWithErrHandling(logger, msg)
			return true
		})
		if err != nil {
			logger.Error("failed to claim chunk", "job_id", payload.JobID, "chunk_index", payload.ChunkIndex, "err", err)
			msgbus.NakWithErrHandling(logger, msg)
			return
		}

		if !claimed {
			logger.Debug("chunk already claimed by another worker, skipping...", "job_id", payload.JobID, "chunk_index", payload.ChunkIndex)
			return
		}
	})
}

// cleanupTempFolders removes the processed temp dirs for a chunk.
func cleanupTempFolders(chunkName string, logger *slog.Logger) {
	if err := removeAll("/tmp/transcode/temp-processed-" + chunkName); err != nil {
		logger.Warn("error removing the temp transcode processed folder", "chunk_name", chunkName, "err", err)
	}
	if err := removeAll("/tmp/denoise/temp-processed-" + chunkName); err != nil {
		logger.Warn("error removing the temp denoise processed folder", "chunk_name", chunkName, "err", err)
	}
}
