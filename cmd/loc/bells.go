package main

import (
	"io"

	"github.com/tdebasis/locutorium/internal/loc"
	"github.com/tdebasis/locutorium/internal/mcpserve"
)

// bellsVerb prints this seat's bells as they ring. What the other end is, and
// why the line is not typed, is in internal/mcpserve/bells.go.
func bellsVerb(w io.Writer) error {
	me, err := loc.Identity()
	if err != nil {
		return err
	}
	return mcpserve.Bells(me, w)
}
