//go:build !unix && !windows

package helper

func processAlive(int) bool { return true }
