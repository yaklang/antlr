package antlr

import (
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var decisionProfileKernel = syscall.NewLazyDLL("kernel32.dll")
var decisionProfileCounter = decisionProfileKernel.NewProc("QueryPerformanceCounter")
var decisionProfileFrequency = sync.OnceValue(func() uint64 {
	var frequency uint64
	decisionProfileKernel.NewProc("QueryPerformanceFrequency").Call(uintptr(unsafe.Pointer(&frequency)))
	return frequency
})

// On Go 1.22, Windows time.Now can return the same value across a prediction.
// The performance counter supplies a monotonic clock for short intervals.
type decisionProfileTime uint64

func decisionProfileNow() decisionProfileTime {
	var ticks uint64
	decisionProfileCounter.Call(uintptr(unsafe.Pointer(&ticks)))
	return decisionProfileTime(ticks)
}

func (start decisionProfileTime) elapsedNanos() uint64 {
	ticks := uint64(decisionProfileNow() - start)
	frequency := decisionProfileFrequency()
	return ticks/frequency*uint64(time.Second) + ticks%frequency*uint64(time.Second)/frequency
}
