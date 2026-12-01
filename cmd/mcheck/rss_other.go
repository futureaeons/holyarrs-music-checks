//go:build !linux

package main

func peakRSSKiB() int64 { return 0 }
