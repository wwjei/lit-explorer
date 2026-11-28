//go:build !windows

package main

func resolveMountPoints(path string) string { return path }
