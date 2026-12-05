//go:build integration

package pgtest

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"github.com/TheLoomLabs/zoidberg/internal/testchild"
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

// The binaries are unpacked once: the second ask finds them and does nothing, and what is left in
// the cache is the unpacked folder alone, so no test run sees half of it.
func TestBinariesAreUnpackedOnce(t *testing.T) {
	if v := libraryVersion(); v == "unknown" || !strings.HasPrefix(v, "v") {
		t.Fatalf("libraryVersion() = %q: the folder would not say which PostgreSQL it holds", v)
	}
	dir := filepath.Join(t.TempDir(), "postgres", "v0")
	first := unpackBinaries(dir)
	if first == "" {
		t.Skip("PostgreSQL binaries could not be unpacked (offline?)")
	}
	if first != dir {
		t.Fatalf("unpacked into %q, want %q", first, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "bin", "pg_ctl")); err != nil {
		t.Fatalf("no pg_ctl in the unpacked folder: %v", err)
	}
	at := time.Now()
	if again := unpackBinaries(dir); again != dir {
		t.Errorf("the second ask gave %q", again)
	}
	// Unpacking takes seconds; finding it ready does not start a server.
	if took := time.Since(at); took > time.Second {
		t.Errorf("the second ask took %v: it unpacked again", took)
	}
	entries, _ := os.ReadDir(filepath.Dir(dir))
	if len(entries) != 1 {
		t.Errorf("the cache holds %d entries, want only the unpacked folder", len(entries))
	}
}

// startAndStop starts a real server from the unpacked binaries and stops it.
func startAndStop(t *testing.T, bin string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	dir := t.TempDir()
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Port(uint32(port)).BinariesPath(bin).
		RuntimePath(filepath.Join(dir, "runtime")).DataPath(filepath.Join(dir, "data")).
		Username(Admin).Password(Admin).Database(Admin).Logger(io.Discard))
	if err := pg.Start(); err != nil {
		t.Fatalf("start from %s: %v", bin, err)
	}
	if err := pg.Stop(); err != nil {
		t.Errorf("stop: %v", err)
	}
}

// fakeUnpack makes work/binaries the way the real step does, a program at a time and slowly, so
// that two runs overlap and a run can be killed with the folder half made. The programs are not
// PostgreSQL: these tests are about how the cache is kept, and TestBinariesAreUnpackedOnce
// is the one that starts a real server from it.
func fakeUnpack(work string) bool {
	bin := filepath.Join(work, "binaries", "bin")
	if os.MkdirAll(bin, 0o755) != nil {
		return false
	}
	for _, f := range []string{"pg_ctl", "initdb", "postgres"} {
		if os.WriteFile(filepath.Join(bin, f), []byte("a program"), 0o755) != nil {
			return false
		}
		time.Sleep(700 * time.Millisecond)
	}
	return true
}

// binariesReady says the folder has the programs a server runs.
func binariesReady(dir string) bool {
	for _, f := range []string{"pg_ctl", "initdb", "postgres"} {
		if _, err := os.Stat(filepath.Join(dir, "bin", f)); err != nil {
			return false
		}
	}
	return true
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// go test runs the packages that start servers at the same time, so two runs find the cache empty
// together. Both unpack, both get working binaries (each starts a real server from them), and what
// is left is one copy, with nothing of their work beside it.
func TestTwoRunsUnpackingAtOnceBothWorkAndLeaveOneCopy(t *testing.T) {
	if dir := os.Getenv("PGTEST_BOTH_DIR"); dir != "" {
		testchild.ExitWithParent()
		if unpackWith(dir, fakeUnpack) == "" {
			os.Exit(3)
		}
		return
	}
	root := filepath.Join(t.TempDir(), "postgres")
	dir := filepath.Join(root, "v0")
	var runs [2]*exec.Cmd
	var out [2]bytes.Buffer
	for i := range runs {
		runs[i] = exec.Command(os.Args[0], "-test.run=^TestTwoRunsUnpackingAtOnceBothWorkAndLeaveOneCopy$")
		runs[i].Env = append(os.Environ(), "PGTEST_BOTH_DIR="+dir)
		runs[i].Stdout, runs[i].Stderr = &out[i], &out[i]
		if err := runs[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range runs {
		if err := c.Wait(); err != nil {
			t.Errorf("run %d did not get the binaries: %v\n%s", i, err, out[i].String())
		}
	}
	if got := names(t, root); len(got) != 1 || got[0] != "v0" {
		t.Errorf("the cache holds %v, want one copy, v0", got)
	}
	if !binariesReady(dir) {
		t.Error("the copy that is left lacks programs")
	}
}

// A run killed while it unpacks leaves its work in a folder of its own, never in the cache itself:
// the next run does not take that for the binaries, and clears it away. A folder in the cache that
// has one program and not the rest, as another tool or an older run could leave, is not taken
// either: it is replaced.
func TestARunKilledHalfwayLeavesNothingTakenAsGood(t *testing.T) {
	if dir := os.Getenv("PGTEST_KILLED_DIR"); dir != "" {
		testchild.ExitWithParent()
		unpackWith(dir, fakeUnpack)
		return
	}
	root := filepath.Join(t.TempDir(), "postgres")
	dir := filepath.Join(root, "v0")
	run := exec.Command(os.Args[0], "-test.run=^TestARunKilledHalfwayLeavesNothingTakenAsGood$")
	run.Env = append(os.Environ(), "PGTEST_KILLED_DIR="+dir)
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	defer run.Process.Kill()
	// It is unpacking once its own folder is there.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		found := false
		for _, n := range names(t, root) {
			found = found || strings.HasPrefix(n, unpackPrefix)
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run never started to unpack")
		}
	}
	time.Sleep(500 * time.Millisecond)
	run.Process.Kill()
	run.Wait()
	if binariesReady(dir) {
		t.Skip("the run unpacked before it could be killed")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("the killed run left %s in the cache", dir)
	}
	leftover := false
	for _, n := range names(t, root) {
		leftover = leftover || strings.HasPrefix(n, unpackPrefix)
	}
	if !leftover {
		t.Error("the killed run left no folder of its work: there is nothing to say it is not taken")
	}
	// A cache folder with pg_ctl and nothing else.
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "pg_ctl"), []byte("not the program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if binariesReady(dir) {
		t.Fatal("a folder with one program is taken as ready")
	}
	got := unpackWith(dir, fakeUnpack)
	if got == "" {
		t.Fatal("the next run could not make the binaries")
	}
	if !binariesReady(dir) {
		t.Error("after the next run, the cache folder lacks programs")
	}
	if left := names(t, root); len(left) != 1 || left[0] != "v0" {
		t.Errorf("the cache holds %v, want one copy, v0 (the dead run's folder cleared)", left)
	}
}
