package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Exit codes of pw. Agents branch on them; there are no others.
const (
	ExitOK      = 0 // done
	ExitError   = 1 // bad input, not found, core unreachable
	ExitRefused = 2 // refused by a start-up or configuration check, or the overseer's terminal is needed
	ExitLimit   = 3 // a limit was reached
	ExitStopped = 4 // stopped by a never list, or the action belongs to someone else
	ExitRunning = 5 // still running or nothing yet; the line printed says how to pick it up
)

var (
	osExit           = os.Exit
	stderr io.Writer = os.Stderr
)

// Exit prints one human line on stderr (none when line is empty) and exits with code.
func Exit(code int, line string) {
	if line != "" {
		fmt.Fprintln(stderr, "pw:", line)
	}
	osExit(code)
}

type codeError struct {
	code int
	msg  string
}

func (e *codeError) Error() string { return e.msg }

// exitErr is an error a command returns to end pw with a given exit code.
func exitErr(code int, format string, a ...any) error {
	return &codeError{code, fmt.Sprintf(format, a...)}
}

// exitCode picks the exit code for an error a command returned.
func exitCode(err error) int {
	var ce *codeError
	var ae *client.Error
	switch {
	case errors.As(err, &ce):
		return ce.code
	case errors.As(err, &ae) && ae.Status == http.StatusForbidden:
		return ExitStopped
	}
	return ExitError
}
