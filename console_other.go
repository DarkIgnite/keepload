//go:build !windows

package main

func hasConsole() bool { return true }
func attachConsole()   {}
func errorBox(string)  {}
