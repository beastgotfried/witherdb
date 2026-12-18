package main

import (
	"testing"
)

func TestRunRejectsUnknownCommand(t *testing.T) {
	if err := run([]string{"unknown"}); err == nil {
		t.Fatal("run() returned nil for unknown command")
	}
}

func TestRunUsesDefaultServeCommand(t *testing.T) {
	// The default server path blocks, so test the command parser through an invalid flag.
	if err := run([]string{"serve", "--bad-flag"}); err == nil {
		t.Fatal("run() returned nil for invalid serve flag")
	}
}
