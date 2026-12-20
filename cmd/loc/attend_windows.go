//go:build windows

package main

import "errors"

// canStartAgent refuses: Windows has no way to replace a process with another
// and keep its id, which is what `attend` rests on.
func canStartAgent() error { return errors.New("'loc attend' does not run on Windows") }

func startAgent(string, []string) error { return canStartAgent() }
