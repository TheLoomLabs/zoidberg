package limit

import (
	"bytes"
	"testing"
)

func TestWriter(t *testing.T) {
	var w Writer
	chunk := bytes.Repeat([]byte("x"), 300<<10)
	for range 5 {
		if n, err := w.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if len(w.Bytes()) != Max {
		t.Errorf("kept %d bytes, want %d", len(w.Bytes()), Max)
	}
}
