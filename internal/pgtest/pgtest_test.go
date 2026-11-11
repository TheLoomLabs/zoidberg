//go:build integration

package pgtest

import (
	"errors"
	"testing"
)

func TestFetchFailed(t *testing.T) {
	tests := []struct {
		msg  string
		want bool
	}{
		{"unable to connect to https://repo1.maven.org/maven2", true},
		{"error fetching postgres: timeout", true},
		{"unable to connect to create database with custom name zoidberg with the following error client", false},
		{"could not start postgres using ...", false},
	}
	for _, tt := range tests {
		if got := fetchFailed(errors.New(tt.msg)); got != tt.want {
			t.Errorf("fetchFailed(%q) = %v, want %v", tt.msg, got, tt.want)
		}
	}
}
