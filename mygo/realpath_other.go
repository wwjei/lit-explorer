//go:build !windows

package main

func resolveMountPoints(path string) (string, error) { return path, nil }
