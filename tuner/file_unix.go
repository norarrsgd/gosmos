//go:build unix

package tuner

import "syscall"

const (
	protectedStatisticsFilesSupported = true
	statisticsReadFlags               = syscall.O_NONBLOCK
)
