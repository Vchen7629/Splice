package pipeline

import "fmt"

type VideoJobMessage struct {
	JobID            string `json:"job_id"`
	TargetResolution string `json:"target_resolution,omitempty"`
	TargetFormat     string `json:"target_format,omitempty"`
	SourceResolution string `json:"source_resolution"`
	StorageURL       string `json:"storage_url"`
	Operation        string `json:"operation"`
}

type ChunkRef struct {
	JobID      string `json:"job_id"`
	ChunkIndex int    `json:"chunk_index"`
}

// returns the key that identifies this chunk in the KV bucket, in form of <jobID>.<chunkIndex>
func (m *ChunkRef) ChunkKVKey() string {
	return fmt.Sprintf("%s.%d", m.JobID, m.ChunkIndex)
}

type VideoChunkMessage struct {
	ChunkRef
	TotalChunks      int     `json:"total_chunks"`
	StorageURL       string  `json:"storage_url"`
	AudioURL         string  `json:"audio_url,omitempty"`
	AudioVideoOffset float64 `json:"audio_video_offset"`
	TargetResolution string  `json:"target_resolution,omitempty"`
	DenoiseQuality   string  `json:"denoise_quality,omitempty"`
	Operation        string  `json:"operation"`
}

type ChunkCompleteMessage struct {
	ChunkRef
	TotalChunks      int     `json:"total_chunks"`
	StorageURL       string  `json:"storage_url"`
	AudioURL         string  `json:"audio_url,omitempty"`
	AudioVideoOffset float64 `json:"audio_video_offset"`
}

type JobCompleteMessage struct {
	JobID string `json:"job_id"`
}

// published on ephemeral core-NATS subject "progress.{job_id}" for progress tracking
// MinProgress is used so if a user refreshes the page while it processes it wont jump back to 0 pct
type ProgressMessage struct {
	JobID       string `json:"job_id"`
	Stage       string `json:"stage"`
	Progress    int    `json:"progress"`
	ChunkIndex  int    `json:"chunk_index,omitempty"`
	TotalChunks int    `json:"total_chunks,omitempty"`
	MinProgress int    `json:"min_progress,omitempty"`
}
