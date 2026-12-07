package gpu

import (
	"os"
	"testing"
)

func TestLive(t *testing.T) {
	if os.Getenv("GPU_LIVE") == "" {
		t.Skip("set GPU_LIVE=1 on a machine with an NVIDIA GPU")
	}
	mib, ok := ForeignMiB("llama-server")
	t.Logf("foreign VRAM: %d MiB (ok=%v)", mib, ok)
	if !ok {
		t.Fatal("NVML not available")
	}
}
