//go:build !windows && !darwin && !linux && !android

package rawlog

func hostOsLine() string { return "" }
