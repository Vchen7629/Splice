package chunkworker

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"
)

// returns the pct of the job's chunks marked processed in processedKV rounded down
// read fresh from KV each call so it's monotonic with multiple horizontally scaled workers
func completedChunksPct(ctx context.Context, processedKV jetstream.KeyValue, jobID string, totalChunks int) (int, error) {
	if totalChunks <= 0 {
		return 0, nil
	}

	prefix := jobID + "."
	lister, err := processedKV.ListKeysFiltered(ctx, prefix+"*")
	if err != nil {
		return 0, fmt.Errorf("failed to list processed chunk keys: %w", err)
	}

	// lister stops its own watcher once all keys are delivered, so no Stop() needed after draining
	completed := 0
	for key := range lister.Keys() {
		if strings.HasPrefix(key, prefix) {
			completed++
		}
	}

	return min(completed*100/totalChunks, 100), nil
}
