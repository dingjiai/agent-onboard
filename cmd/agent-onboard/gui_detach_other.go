//go:build !windows

package main

func detachGUIWorker() (bool, error) { return false, nil }

func cleanupStaleOldBinary() {}
