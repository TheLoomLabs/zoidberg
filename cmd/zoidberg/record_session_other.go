//go:build !unix

package main

import (
	"errors"
	"io"
)

func recordSession(string, io.Reader, io.Writer, io.Writer) ([]captured, error) {
	return nil, errors.New("record needs macOS or Linux")
}

func recordShellKind(string) (string, error) { return "", errors.New("record needs macOS or Linux") }
