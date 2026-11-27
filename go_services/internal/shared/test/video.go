//go:build unit

package test

import (
	"fmt"
	"os/exec"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// generates a minimal block H.264 video of given duration at path
func MakeVideoChunk(t *testing.T, path string, duration_s int) {
	t.Helper()
	cmd := exec.Command(
		"ffmpeg",
		"-f", "lavfi",
		"-i", fmt.Sprintf("color=c=black:s=320x240:d=%d", duration_s),
		"-c:v", "libx264",
		"-t", strconv.Itoa(duration_s),
		"-y",
		path,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "failed to generate test video chunk: %s", out)
}
