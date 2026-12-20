package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const memorySample = 2 * time.Second

// watchMemory samples how much memory the host has available until the
// returned function is called, which describes the largest drop. It covers
// every process on the host, including the scripted adapters, so run on an
// otherwise idle host. It describes nothing where /proc/meminfo is missing.
func watchMemory() func() string {
	before, ok := availableMemory("/proc/meminfo")
	if !ok {
		return func() string { return "" }
	}
	lowest := before
	done := make(chan struct{})
	var group sync.WaitGroup
	group.Go(func() {
		ticker := time.NewTicker(memorySample)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if now, ok := availableMemory("/proc/meminfo"); ok {
					lowest = min(lowest, now)
				}
			}
		}
	})
	return func() string {
		close(done)
		group.Wait()
		return memoryUse(before, lowest)
	}
}

// memoryUse describes the drop between two MemAvailable readings in kB.
func memoryUse(before, lowest int) string {
	return fmt.Sprintf(", up to %d MB more host memory in use", (before-lowest)/1024)
}

// availableMemory reads MemAvailable in kB.
func availableMemory(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[0] == "MemAvailable:" {
			value, err := strconv.Atoi(fields[1])
			return value, err == nil
		}
	}
	return 0, false
}
