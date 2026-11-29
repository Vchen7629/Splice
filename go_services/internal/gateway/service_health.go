package gateway

import (
	"log/slog"
	"net/http"
)

type ServiceURLs struct {
	ChunkWorker     string
	Recombiner      string
	VideoUpscaling  string
	FormatConverter string
}

// returns the service url for specified stage and if its probable for health checks
func (s ServiceURLs) forStage(stage string) (string, bool) {
	var url string
	switch stage {
	case "chunk-worker":
		url = s.ChunkWorker
	case "video-recombiner":
		url = s.Recombiner
	case "video-upscaling":
		url = s.VideoUpscaling
	case "format-converter":
		url = s.FormatConverter
	}
	return url, url != ""
}

func isServiceHealthy(httpClient *http.Client, baseURL string, logger *slog.Logger) bool {
	resp, err := httpClient.Get(baseURL + "/health")
	if err != nil {
		return false
	}
	defer func() {
		err := resp.Body.Close()
		if err != nil {
			logger.Error("error closing resp body", "err", err)
		}
	}()

	return resp.StatusCode == http.StatusOK
}
