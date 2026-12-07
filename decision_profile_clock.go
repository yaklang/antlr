//go:build !windows

package antlr

import "time"

type decisionProfileTime time.Time

func decisionProfileNow() decisionProfileTime {
	return decisionProfileTime(time.Now())
}

func (start decisionProfileTime) elapsedNanos() uint64 {
	return uint64(time.Since(time.Time(start)).Nanoseconds())
}
