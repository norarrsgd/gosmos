//go:build !unix

package tuner

const (
	protectedStatisticsFilesSupported = false
	statisticsReadFlags               = 0
)
