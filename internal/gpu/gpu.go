// Package gpu reports how much NVIDIA GPU memory other programs use, through
// the driver's NVML library loaded at run time with purego (no cgo, no
// nvidia-smi). Without an NVIDIA driver it reports nothing.
package gpu

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// nvmlProcessInfo_v3: {pid uint32; usedGpuMemory uint64; gpuInstanceId,
// computeInstanceId uint32}.
type processInfo struct {
	PID               uint32
	_                 uint32
	UsedGPUMemory     uint64
	GPUInstanceID     uint32
	ComputeInstanceID uint32
}

const notAvailable = ^uint64(0)

var (
	once      sync.Once
	loadErr   error
	initFn    func() int32
	countFn   func(*uint32) int32
	handleFn  func(uint32, *uintptr) int32
	computeFn func(uintptr, *uint32, *processInfo) int32
	graphicFn func(uintptr, *uint32, *processInfo) int32
)

func load() {
	var lib uintptr
	for _, p := range []string{"libnvidia-ml.so.1", "/run/opengl-driver/lib/libnvidia-ml.so.1", "/usr/lib/x86_64-linux-gnu/libnvidia-ml.so.1", "/usr/lib64/libnvidia-ml.so.1"} {
		if h, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_GLOBAL); err == nil {
			lib = h
			break
		}
	}
	if lib == 0 {
		loadErr = fmt.Errorf("NVML not found")
		return
	}
	purego.RegisterLibFunc(&initFn, lib, "nvmlInit_v2")
	purego.RegisterLibFunc(&countFn, lib, "nvmlDeviceGetCount_v2")
	purego.RegisterLibFunc(&handleFn, lib, "nvmlDeviceGetHandleByIndex_v2")
	purego.RegisterLibFunc(&computeFn, lib, "nvmlDeviceGetComputeRunningProcesses_v3")
	purego.RegisterLibFunc(&graphicFn, lib, "nvmlDeviceGetGraphicsRunningProcesses_v3")
	if rc := initFn(); rc != 0 {
		loadErr = fmt.Errorf("nvmlInit failed: %d", rc)
	}
}

// ForeignMiB sums GPU memory held by processes whose name is not in skip
// (e.g. "llama-server"). ok is false when NVML is unavailable.
func ForeignMiB(skip ...string) (mib int, ok bool) {
	once.Do(load)
	if loadErr != nil {
		return 0, false
	}
	var n uint32
	if countFn(&n) != 0 {
		return 0, false
	}
	seen := map[uint32]bool{}
	var total uint64
	for i := uint32(0); i < n; i++ {
		var dev uintptr
		if handleFn(i, &dev) != 0 {
			continue
		}
		for _, f := range []func(uintptr, *uint32, *processInfo) int32{computeFn, graphicFn} {
			for _, p := range processes(f, dev) {
				if seen[p.PID] || p.UsedGPUMemory == notAvailable {
					continue
				}
				seen[p.PID] = true
				if skipped(p.PID, skip) {
					continue
				}
				total += p.UsedGPUMemory
			}
		}
	}
	return int(total >> 20), true
}

func processes(f func(uintptr, *uint32, *processInfo) int32, dev uintptr) []processInfo {
	count := uint32(64)
	buf := make([]processInfo, count)
	if rc := f(dev, &count, (*processInfo)(unsafe.Pointer(&buf[0]))); rc != 0 {
		return nil
	}
	return buf[:count]
}

func skipped(pid uint32, names []string) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return false
	}
	comm := strings.TrimSpace(string(b))
	for _, n := range names {
		if strings.HasPrefix(n, comm) || strings.HasPrefix(comm, n) {
			return true
		}
	}
	return false
}
