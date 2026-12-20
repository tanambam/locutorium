//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func canStartAgent() error { return nil }

// startAgent replaces this process with the agent. It returns only when that
// failed.
//
// THE BROKEN-PIPE SIGNAL IS PUT BACK FIRST. main ignores it for this tool's
// own sake, and an ignored signal stays ignored in the program that replaces
// this one, and in everything that program starts. A CAUGHT signal does not: it
// goes back to its default there. So the signal is caught, by a channel nobody
// reads. signal.Reset is not enough, because it leaves an ignored one ignored.
func startAgent(path string, command []string) error {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	err := syscall.Exec(path, command, os.Environ())
	return fmt.Errorf("cannot start the agent: %s: %v", path, err)
}
