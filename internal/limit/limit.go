// Package limit bounds how much of a command's output is kept in memory.
package limit

// Max is how much of each of a command's stdout and stderr is kept: 1 MiB.
const Max = 1 << 20

// Writer keeps the first Max bytes written to it and drops the rest, while
// reporting every write as complete, so the command never blocks on it.
type Writer struct{ buf []byte }

func (w *Writer) Write(p []byte) (int, error) {
	if room := Max - len(w.buf); room > 0 {
		w.buf = append(w.buf, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

// Bytes returns what was kept.
func (w *Writer) Bytes() []byte { return w.buf }
