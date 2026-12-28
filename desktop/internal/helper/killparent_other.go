//go:build !unix

package helper

func killParentProcess() error { return nil }
