//go:build integration

package s3store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"

	"encoding/json/v2"

	"github.com/TheLoomLabs/zoidberg/internal/versitytest"
	"github.com/TheLoomLabs/zoidberg/store"

	"github.com/TheLoomLabs/zoidberg/internal/testchild"
)

const (
	testTTL   = 2 * time.Second
	testRenew = 400 * time.Millisecond
	testGrace = 400 * time.Millisecond
)

func testConfig(endpoint, bucket string) Config {
	return Config{
		Bucket: bucket, Prefix: "team/state", Endpoint: endpoint, PathStyle: true, Region: "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider(versitytest.AccessKey, versitytest.SecretKey, ""),
		TTL:         testTTL, Renew: testRenew, Grace: testGrace,
		HTTPClient: slowWrites(),
	}
}

// slowWrites is, when S3STORE_TEST_PUT_DELAY is set (a duration such as 700ms), a client that
// holds every write back by that long: what a process that is starved of CPU looks like to a
// lease, whose renewals then arrive late. It is how the tests that depend on a renewal's timing
// are made to fail on purpose; unset, there is no client of its own and nothing changes.
func slowWrites() *http.Client {
	d, err := time.ParseDuration(os.Getenv("S3STORE_TEST_PUT_DELAY"))
	if err != nil || d <= 0 {
		return nil
	}
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			time.Sleep(d)
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

// machine is a store of its own, as another computer would have.
func machine(t testing.TB, srv *versitytest.Server, bucket, who string) store.Store {
	t.Helper()
	c := testConfig(srv.Endpoint, bucket)
	c.Who = who
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func setup(t testing.TB) (*versitytest.Server, string) {
	srv := versitytest.Start(t)
	return srv, srv.Bucket(t, "zoidberg-test")
}

// TestMain lets the tests start themselves as the processes that race for a
// lock.
func TestMain(m *testing.M) {
	if os.Getenv("S3STORE_HELPER") != "" {
		helper()
		return
	}
	os.Exit(m.Run())
}

// helper takes the lock at the time it is told to, says whether it got it,
// and holds it until it is killed or told to stop.
func helper() {
	testchild.ExitWithParent()
	c := testConfig(os.Getenv("S3STORE_ENDPOINT"), os.Getenv("S3STORE_BUCKET"))
	c.Who = os.Getenv("S3STORE_HELPER")
	st, err := New(context.Background(), c)
	if err != nil {
		fmt.Println("ERROR", err)
		return
	}
	var at int64
	fmt.Sscan(os.Getenv("S3STORE_AT"), &at)
	time.Sleep(time.Until(time.Unix(0, at)))
	l, err := st.Dir("s/r/a/target-prod").Lock(context.Background())
	switch {
	case errors.Is(err, store.ErrLocked):
		fmt.Println("LOCKED", err)
		return
	case err != nil:
		fmt.Println("ERROR", err)
		return
	}
	if err := l.SaveState(context.Background(), []byte(`{"run_id":"`+c.Who+`"}`)); err != nil {
		fmt.Println("ERROR", err)
		return
	}
	fmt.Println("WON")
	if os.Getenv("S3STORE_HOLD") == "forever" {
		select {}
	}
	time.Sleep(500 * time.Millisecond)
	l.Close()
}

func spawn(t testing.TB, srv *versitytest.Server, bucket, who string, at time.Time, hold string) (*exec.Cmd, *bufio.Scanner) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=NONE")
	cmd.Env = append(os.Environ(), "S3STORE_HELPER="+who, "S3STORE_ENDPOINT="+srv.Endpoint, "S3STORE_BUCKET="+bucket,
		fmt.Sprint("S3STORE_AT=", at.UnixNano()), "S3STORE_HOLD="+hold)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, bufio.NewScanner(out)
}

// Six processes ask for the same lock at the same instant: one gets it.
func TestProcessesRaceForTheLock(t *testing.T) {
	srv, bucket := setup(t)
	at := time.Now().Add(2 * time.Second)
	var scans []*bufio.Scanner
	var cmds []*exec.Cmd
	for i := range 6 {
		cmd, sc := spawn(t, srv, bucket, fmt.Sprintf("p%d", i), at, "")
		cmds, scans = append(cmds, cmd), append(scans, sc)
	}
	won, locked := 0, 0
	for _, sc := range scans {
		if !sc.Scan() {
			t.Fatalf("a process said nothing: %v", sc.Err())
		}
		switch line := sc.Text(); {
		case line == "WON":
			won++
		case strings.HasPrefix(line, "LOCKED"):
			locked++
			if !strings.Contains(line, "holds") {
				t.Errorf("the refusal doesn't say who holds it: %s", line)
			}
		default:
			t.Errorf("unexpected: %s", line)
		}
	}
	for _, c := range cmds {
		c.Wait()
	}
	if won != 1 || locked != 5 {
		t.Errorf("%d won, %d refused, want 1 and 5", won, locked)
	}
}

// A holder that is killed leaves its lock, which blocks others until the
// lease lapses; then another takes over and finds the state the dead one saved.
func TestCrashedHolder(t *testing.T) {
	srv, bucket := setup(t)
	cmd, sc := spawn(t, srv, bucket, "crashing", time.Now(), "forever")
	if !sc.Scan() || sc.Text() != "WON" {
		t.Fatalf("the holder: %q %v", sc.Text(), sc.Err())
	}
	cmd.Process.Signal(syscall.SIGKILL)
	cmd.Wait()
	killed := time.Now()

	d := machine(t, srv, bucket, "alice").Dir("s/r/a/target-prod")
	if _, err := d.Lock(t.Context()); !errors.Is(err, store.ErrLocked) || !strings.Contains(err.Error(), "crashing") {
		t.Fatalf("right after the crash: %v", err)
	}
	if err := d.Held(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("Held: %v", err)
	}
	var l store.Lease
	var err error
	for time.Since(killed) < 10*time.Second {
		if l, err = d.Lock(t.Context()); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("never taken over: %v", err)
	}
	defer l.Close()
	if took := time.Since(killed); took < testTTL/2-testRenew {
		t.Errorf("taken over after %v, before the dead holder's lease could have run out", took)
	}
	if got, err := d.LoadState(t.Context()); err != nil || string(got) != `{"run_id":"crashing"}` {
		t.Errorf("state = %s, %v", got, err)
	}
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"alice"}`)); err != nil {
		t.Error(err)
	}
}

// Another machine sees the state, the runs and the lock.
func TestSharedBetweenMachines(t *testing.T) {
	srv, bucket := setup(t)
	alice, bob := machine(t, srv, bucket, "alice"), machine(t, srv, bucket, "bob")
	key := "s/r/a/target-prod/host-db"
	da, db := alice.Dir(key), bob.Dir(key)
	if _, err := db.LoadState(t.Context()); !errors.Is(err, store.ErrNotExist) {
		t.Fatalf("no state yet: %v", err)
	}
	la, err := da.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Held(t.Context()); !errors.Is(err, store.ErrLocked) || !strings.Contains(err.Error(), "alice") {
		t.Errorf("bob sees: %v", err)
	}
	if _, err := db.Lock(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("bob locks: %v", err)
	}
	if err := la.SaveState(t.Context(), []byte(`{"run_id":"r1"}`)); err != nil {
		t.Fatal(err)
	}
	ap, _ := da.Audit().Appender(t.Context(), "r1")
	ap.Append([]byte(`{"run_id":"r1","run":"start"}`))
	ap.Append([]byte(`{"run_id":"r1","step":"a"}`))
	ap.Close()
	la.Close()
	// Bob resumes: the lock is free, the state and the lines are Alice's.
	lb, err := db.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lb.Close()
	if got, err := db.LoadState(t.Context()); err != nil || string(got) != `{"run_id":"r1"}` {
		t.Errorf("state = %s, %v", got, err)
	}
	if got := readAll(t, bob.Dir(key).Audit()); len(got) != 2 || !strings.Contains(got[1], `"step":"a"`) {
		t.Errorf("lines = %v", got)
	}
	if err := lb.SaveState(t.Context(), []byte(`{"run_id":"r1","completed":["a"]}`)); err != nil {
		t.Error(err)
	}
	keys, err := bob.Keys(t.Context(), func(err error) { t.Error(err) })
	if err != nil || len(keys) != 1 || keys[0] != key {
		t.Errorf("Keys = %v, %v", keys, err)
	}
	if _, err := bob.Dir("s/r/other").Audit().Appender(t.Context(), "r9"); err != nil {
		t.Fatal(err)
	}
	if err := bob.Dir("s/r/none").Audit().Read(t.Context(), func(store.Line) bool { return true }); !errors.Is(err, store.ErrNotExist) {
		t.Errorf("no log: %v", err)
	}
}

func readAll(t testing.TB, a store.Audit) []string {
	t.Helper()
	var out []string
	if err := a.Read(t.Context(), func(l store.Line) bool { out = append(out, string(l.Data)); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

// A holder that is slow, or asleep, past its lease finds its writes refused,
// and the new holder's state stands.
func TestStaleHolderIsFenced(t *testing.T) {
	srv, bucket := setup(t)
	alice, bob := machine(t, srv, bucket, "alice"), machine(t, srv, bucket, "bob")
	key := "s/r/a/target-prod"
	old, err := alice.Dir(key).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old","n":1}`)); err != nil {
		t.Fatal(err)
	}
	asleep(old)
	var cur store.Lease
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if cur, err = bob.Dir(key).Lock(t.Context()); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("bob never took over: %v", err)
	}
	defer cur.Close()
	// The old holder wakes before the new one has saved anything: refused,
	// so the new holder's own first save still goes through.
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old","n":2}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale save after the takeover: %v, want ErrLost", err)
	}
	if err := cur.SaveState(t.Context(), []byte(`{"run_id":"new"}`)); err != nil {
		t.Fatalf("the new holder's save: %v", err)
	}
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old","n":3}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale save: %v, want ErrLost", err)
	}
	select {
	case <-old.Lost():
	default:
		t.Error("the lease isn't marked lost")
	}
	if err := old.RemoveState(t.Context()); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale remove: %v", err)
	}
	if _, err := old.RewriteAudit(t.Context(), func([]byte) bool { return false }); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale rewrite: %v", err)
	}
	if got, _ := bob.Dir(key).LoadState(t.Context()); string(got) != `{"run_id":"new"}` {
		t.Errorf("state = %s", got)
	}
	// Closing it doesn't release the lock that is bob's now.
	old.Close()
	if _, err := alice.Dir(key).Lock(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("the old holder's Close let go of bob's lock: %v", err)
	}
}

// asleep makes a lease behave as one whose process is suspended: nothing
// renews it, and it doesn't notice that time passes, as before it wakes.
func asleep(l store.Lease) {
	o := l.(*lease)
	o.stopRenewing()
	o.timer.Stop()
	o.mu.Lock()
	o.monoEnd, o.wallEnd = time.Now().Add(time.Hour), time.Now().Add(time.Hour)
	o.mu.Unlock()
}

// A takeover when the state was never written: the old holder's first save
// can't land over the new one's either, whichever of them saves first.
func TestFencedWithNoStateYet(t *testing.T) {
	srv, bucket := setup(t)
	alice := machine(t, srv, bucket, "alice")
	old, _ := alice.Dir("s/r/a").Lock(t.Context())
	asleep(old)
	// The old holder's lock has lapsed, as it does TTL and Grace after its last renewal: the
	// object is made that old, which is what a taker looks at, so the test does not wait for
	// the time to pass. The new holder's lease is long, because the test measures no lease: a
	// short one is lost by a machine that is a second late, which has nothing to do with
	// fencing.
	lock := filepath.Join(srv.Dir(), bucket, "team/state/s/r/a/lock")
	if err := os.Chtimes(lock, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	c := testConfig(srv.Endpoint, bucket)
	c.Who, c.TTL = "bob", time.Minute
	bob, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := bob.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	// The stale holder saves first, before the new one has saved anything.
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old"}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale first save: %v", err)
	}
	if err := cur.SaveState(t.Context(), []byte(`{"run_id":"new"}`)); err != nil {
		t.Fatalf("the new holder's save: %v", err)
	}
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old"}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale save: %v", err)
	}
	if got, _ := bob.Dir("s/r/a").LoadState(t.Context()); string(got) != `{"run_id":"new"}` {
		t.Errorf("state = %s", got)
	}
	// A removed state is fenced too: nothing is ever absent for a stale write to create.
	if err := cur.RemoveState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.Dir("s/r/a").LoadState(t.Context()); !errors.Is(err, store.ErrNotExist) {
		t.Errorf("after RemoveState: %v", err)
	}
	if err := old.SaveState(t.Context(), []byte(`{"run_id":"old"}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a stale save after a remove: %v", err)
	}
	if _, err := bob.Dir("s/r/a").LoadState(t.Context()); !errors.Is(err, store.ErrNotExist) {
		t.Errorf("the stale save landed: %v", err)
	}
}

// A lease whose lock object someone else replaced is lost at its next
// renewal, which stops the run.
func TestLeaseLostWhenTakenOver(t *testing.T) {
	srv, bucket := setup(t)
	alice := machine(t, srv, bucket, "alice")
	l, err := alice.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	d := alice.Dir("s/r/a").(*dir)
	// unlock by hand: overwrite the lock with another holder's, whatever its version
	body, _ := json.Marshal(lockRecord{Who: "bob", Token: "x", Since: time.Now()})
	if _, err := d.s.put(t.Context(), d.lockKey(), body, "", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.Lost():
	case <-time.After(5 * testRenew):
		t.Fatal("the lease was not lost within a renewal or two")
	}
}

// A lease that can't be renewed because the store can't be reached is lost
// when it lapses, not before.
func TestLeaseLostWhenTheStoreIsUnreachable(t *testing.T) {
	srv, bucket := setup(t)
	var down atomic.Bool
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if down.Load() {
			return nil, errors.New("network is down")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	down.Store(true)
	began := time.Now()
	// Lost TTL/2 after the last renewal began, which was at most one
	// renewal ago: not at TTL.
	select {
	case <-l.Lost():
		if took := time.Since(began); took > testTTL/2+testRenew {
			t.Errorf("lost after %v", took)
		}
	case <-time.After(testTTL):
		t.Fatal("not lost within the TTL")
	}
	if err := l.SaveState(t.Context(), []byte("{}")); !errors.Is(err, store.ErrLost) {
		t.Errorf("a save after the loss: %v", err)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The newest runs of a long history are read without reading the history.
func TestReadBackwardStopsEarly(t *testing.T) {
	srv, bucket := setup(t)
	var requests, gets atomic.Int64
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "" {
			gets.Add(1)
		}
		requests.Add(1)
		return http.DefaultTransport.RoundTrip(r)
	})}
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	d := st.Dir("s/r/a/target-prod").(*dir)
	// 60 days of 8 invocations each.
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i := range 60 {
		for j := range 8 {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				at := day.AddDate(0, 0, i).Add(time.Duration(j) * time.Hour)
				key := fmt.Sprintf("%saudit/%s/%s-run%d-%d-x.jsonl", d.base, at.Format("2006/01/02"), at.Format("150405.000000000"), i, j)
				line := fmt.Sprintf(`{"run_id":"run%d-%d","n":1}`+"\n"+`{"run_id":"run%d-%d","n":2}`+"\n", i, j, i, j)
				if _, err := st.(*s3Store).put(t.Context(), key, []byte(line), "", false); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	requests.Store(0)
	gets.Store(0)
	var first []string
	err = d.Audit().ReadBackward(t.Context(), func(l store.Line) bool {
		first = append(first, string(l.Data))
		return len(first) < 3
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`{"run_id":"run59-7","n":2}`, `{"run_id":"run59-7","n":1}`, `{"run_id":"run59-6","n":2}`}; !equal(first, want) {
		t.Errorf("newest first: %v, want %v", first, want)
	}
	// 480 objects, and three lines read: a few lists and two objects.
	if requests.Load() > 8 || gets.Load() > 2 {
		t.Errorf("%d requests, %d object reads for the newest lines of 480 objects", requests.Load(), gets.Load())
	}
	// Read sees everything, oldest first.
	n := 0
	var firstLine string
	d.Audit().Read(t.Context(), func(l store.Line) bool {
		if n == 0 {
			firstLine = string(l.Data)
		}
		n++
		return true
	})
	if n != 960 || firstLine != `{"run_id":"run0-0","n":1}` {
		t.Errorf("Read: %d lines, first %s", n, firstLine)
	}
}

func equal(a, b []string) bool {
	return len(a) == len(b) && strings.Join(a, "\n") == strings.Join(b, "\n")
}

// runs clean drops the lines of some runs and leaves the others, including a
// line another invocation wrote meanwhile.
func TestRewriteAudit(t *testing.T) {
	srv, bucket := setup(t)
	st := machine(t, srv, bucket, "alice")
	d := st.Dir("s/r/a/target-prod")
	for _, run := range []string{"r1", "r2"} {
		ap, _ := d.Audit().Appender(t.Context(), run)
		ap.Append([]byte(`{"run_id":"` + run + `","n":1}`))
		ap.Append([]byte(`{"run_id":"` + run + `","n":2}`))
		ap.Close()
		time.Sleep(2 * time.Millisecond)
	}
	big := `{"run_id":"r2","error":"` + strings.Repeat("x", 3<<20) + `"}`
	ap, _ := d.Audit().Appender(t.Context(), "r2")
	ap.Append([]byte(big))
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	drop := func(r string) func([]byte) bool {
		return func(line []byte) bool { return !strings.Contains(string(line), `"`+r+`"`) }
	}
	left, err := l.RewriteAudit(t.Context(), drop("r1"))
	if err != nil || !left {
		t.Fatalf("drop r1: %v, %v", left, err)
	}
	// Another invocation appends while the lock is held, as a refusal does.
	ap2, _ := d.Audit().Appender(t.Context(), "r3")
	ap2.Append([]byte(`{"run_id":"r3","run":"refused"}`))
	got := readAll(t, d.Audit())
	if len(got) != 4 || strings.Contains(strings.Join(got, ""), `"r1"`) || len(got[2]) != len(big) {
		t.Errorf("after dropping r1: %d lines", len(got))
	}
	left, err = l.RewriteAudit(t.Context(), drop("r2"))
	if err != nil || !left {
		t.Fatalf("drop r2: %v, %v", left, err)
	}
	if got := readAll(t, d.Audit()); len(got) != 1 || !strings.Contains(got[0], "r3") {
		t.Errorf("after dropping r2: %v", got)
	}
	left, err = l.RewriteAudit(t.Context(), func([]byte) bool { return false })
	if err != nil || left {
		t.Fatalf("drop all: %v, %v", left, err)
	}
	if err := d.Audit().Read(t.Context(), func(store.Line) bool { return true }); !errors.Is(err, store.ErrNotExist) {
		t.Errorf("an emptied log: %v", err)
	}
	if err := l.RemoveState(t.Context()); err != nil {
		t.Errorf("removing no state: %v", err)
	}
}

// A bucket that isn't there is said at once.
func TestNoSuchBucket(t *testing.T) {
	srv, _ := setup(t)
	c := testConfig(srv.Endpoint, "nope")
	if _, err := New(t.Context(), c); err == nil || !strings.Contains(err.Error(), `bucket "nope"`) {
		t.Errorf("err = %v", err)
	}
	if _, err := New(t.Context(), Config{}); err == nil {
		t.Error("no bucket")
	}
}

// A renewal that hangs can't keep a holder going past its margin: it stops
// at TTL/2 after its last good renewal, and another run can only take the lock
// over after TTL plus the grace, so they never both run.
func TestHungRenewalDoesNotOverlap(t *testing.T) {
	srv, bucket := setup(t)
	var hang atomic.Bool
	c := testConfig(srv.Endpoint, bucket)
	c.Who = "alice"
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if hang.Load() && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/lock") {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	alice, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	bob := machine(t, srv, bucket, "bob")
	l, err := alice.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(testRenew + testRenew/2) // one good renewal
	hang.Store(true)
	var lostAt atomic.Int64
	go func() { <-l.Lost(); lostAt.Store(time.Now().UnixNano()) }()
	var took store.Lease
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if took, err = bob.Dir("s/r/a").Lock(t.Context()); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("bob never took over: %v", err)
	}
	defer took.Close()
	takenAt := time.Now()
	la := lostAt.Load()
	if la == 0 || time.Unix(0, la).After(takenAt) {
		t.Errorf("alice stopped at %v, bob took over at %v: they overlapped", time.Unix(0, la), takenAt)
	}
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"old"}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("alice's save: %v", err)
	}
}

// What a machine's own clock says changes nothing: the age of a lock is the
// server's.
func TestWrongClocksChangeNothing(t *testing.T) {
	srv, bucket := setup(t)
	alice, bob := machine(t, srv, bucket, "alice"), machine(t, srv, bucket, "bob")
	key := "s/r/a"
	l, err := alice.Dir(key).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	lock, err := alice.(*s3Store).getObject(t.Context(), alice.Dir(key).(*dir).lockKey())
	if err != nil || lock.serverAt.IsZero() {
		t.Fatalf("the server sends no time: %+v, %v", lock, err)
	}
	// Bob's clock is an hour ahead: a lock judged by it would be long expired.
	t.Cleanup(func() { localNow = time.Now })
	localNow = func() time.Time { return time.Now().Add(time.Hour) }
	if _, err := bob.Dir(key).Lock(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("a clock an hour ahead took a live lock: %v", err)
	}
	if err := bob.Dir(key).Held(t.Context()); !errors.Is(err, store.ErrLocked) {
		t.Errorf("Held with a clock an hour ahead: %v", err)
	}
	// And one an hour behind doesn't keep a dead lock alive.
	localNow = func() time.Time { return time.Now().Add(-time.Hour) }
	asleep(l)
	slept := time.Now()
	var got store.Lease
	for time.Since(slept) < 15*time.Second {
		if got, err = bob.Dir(key).Lock(t.Context()); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("a clock an hour behind never took over: %v", err)
	}
	got.Close()
	if took := time.Since(slept); took > testTTL+testGrace+3*time.Second {
		t.Errorf("taken over after %v", took)
	}
}

// A write that lands while its answer is lost is not a conflict with
// ourselves: the SDK retries it, the retry finds the object changed, and the
// holder reads it to see whose it is.
func TestLostAnswerIsNotALostLease(t *testing.T) {
	srv, bucket := setup(t)
	var drop atomic.Bool
	var suffix atomic.Value
	suffix.Store("")
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, suffix.Load().(string)) && drop.CompareAndSwap(true, false) {
			resp, err := http.DefaultTransport.RoundTrip(r) // it lands
			if err == nil {
				resp.Body.Close()
			}
			return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	arm := func(key string) { suffix.Store(key); drop.Store(true) }

	// The lock's creation.
	arm("/lock")
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatalf("a lock whose creation answer was lost: %v", err)
	}
	defer l.Close()
	if drop.Load() {
		t.Fatal("nothing was dropped")
	}
	// A save.
	arm("/state.json")
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"r"}`)); err != nil {
		t.Fatalf("a save whose answer was lost: %v", err)
	}
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"r","n":2}`)); err != nil {
		t.Fatalf("the next save: %v", err)
	}
	if got, _ := st.Dir("s/r/a").LoadState(t.Context()); string(got) != `{"run_id":"r","n":2}` {
		t.Errorf("state = %s", got)
	}
	// Renewals, each with a lost answer, for longer than the lease's margin.
	end := time.Now().Add(testTTL)
	for time.Now().Before(end) {
		arm("/lock")
		time.Sleep(testRenew / 2)
	}
	select {
	case <-l.Lost():
		t.Fatal("a renewal whose answer was lost lost the lease")
	default:
	}
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"r","n":3}`)); err != nil {
		t.Errorf("after the renewals: %v", err)
	}
	// But a holder that really was replaced still loses.
	body, _ := json.Marshal(lockRecord{Who: "bob", Token: "x", Since: time.Now()})
	d := st.Dir("s/r/a").(*dir)
	if _, err := d.s.put(t.Context(), d.lockKey(), body, "", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.Lost():
	case <-time.After(5 * testRenew):
		t.Fatal("a holder that was replaced did not lose the lease")
	}
}

// A renewal slower than the margin allows is refused when the store is set up.
func TestRenewMustBeWellInsideTheTTL(t *testing.T) {
	srv, bucket := setup(t)
	c := testConfig(srv.Endpoint, bucket)
	c.Renew = c.TTL / 2
	if _, err := New(t.Context(), c); err == nil || !strings.Contains(err.Error(), "too seldom") {
		t.Errorf("err = %v", err)
	}
}

// A renewal changes the lock object's version, or a taker that read the lock
// before a late renewal would still pass its If-Match.
func TestRenewalChangesTheVersion(t *testing.T) {
	srv, bucket := setup(t)
	st := machine(t, srv, bucket, "alice")
	d := st.Dir("s/r/a").(*dir)
	l, err := d.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, first, err := d.readLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The renewal comes every testRenew; how soon after that it lands is the machine's, so the
	// test waits for the version to change, with a deadline, and not for a time that guesses.
	var second object
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, second, err = d.readLock(t.Context()); err != nil || second.etag != first.etag || time.Now().After(deadline) {
			break
		}
		select {
		case <-l.Lost():
			// Not a renewal that changes nothing: a machine so slow that the lease, which is good
			// for a second after a renewal began, ran out before the first one. Say that.
			t.Fatal("the lease was lost before it renewed: the machine was too slow for the test's 2 s lease")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err != nil || second.etag == first.etag {
		t.Errorf("version %s then %s, %v", first.etag, second.etag, err)
	}
}

// Unlock takes the lock from a holder that is alive but known to be dead, and
// the holder, if it isn't, can write nothing more.
func TestUnlock(t *testing.T) {
	srv, bucket := setup(t)
	alice, bob := machine(t, srv, bucket, "alice"), machine(t, srv, bucket, "bob")
	key := "s/r/a/target-prod"
	du := bob.Dir(key).(store.Unlocker)
	if held, err := du.Unlock(t.Context()); err != nil || held != "" {
		t.Fatalf("nothing locked: %q, %v", held, err)
	}
	l, err := alice.Dir(key).Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"r"}`)); err != nil {
		t.Fatal(err)
	}
	held, err := du.Unlock(t.Context())
	if err != nil || !strings.Contains(held, "alice") {
		t.Fatalf("Unlock = %q, %v", held, err)
	}
	// Alice's next write is refused, though she hasn't noticed yet, and she
	// then knows.
	if err := l.SaveState(t.Context(), []byte(`{"run_id":"r","n":2}`)); !errors.Is(err, store.ErrLost) {
		t.Errorf("a save after the unlock: %v", err)
	}
	select {
	case <-l.Lost():
	case <-time.After(5 * testRenew):
		t.Error("the holder never found out")
	}
	if got, err := bob.Dir(key).LoadState(t.Context()); err != nil || string(got) != `{"run_id":"r"}` {
		t.Errorf("the state is %s, %v", got, err)
	}
	nl, err := bob.Dir(key).Lock(t.Context())
	if err != nil {
		t.Fatalf("locking after an unlock: %v", err)
	}
	nl.Close()

	// A lock object that isn't one can be unlocked, and nothing else clears it.
	d := alice.Dir("s/r/b").(*dir)
	if _, err := d.s.put(t.Context(), d.lockKey(), []byte("not json"), "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Lock(t.Context()); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("an unreadable lock: %v", err)
	}
	if held, err := d.Unlock(t.Context()); err != nil || held == "" {
		t.Errorf("Unlock of an unreadable lock: %q, %v", held, err)
	}
	if l, err := d.Lock(t.Context()); err != nil {
		t.Errorf("after: %v", err)
	} else {
		l.Close()
	}
}

// The store is opened from the targets file's settings, which can't hold a
// credential.
func TestOpenFromSettings(t *testing.T) {
	srv, bucket := setup(t)
	t.Setenv("AWS_ACCESS_KEY_ID", versitytest.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", versitytest.SecretKey)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	settings := fmt.Sprintf(`{"bucket": %q, "prefix": "team", "region": "us-east-1", "endpoint": %q, "path_style": true}`, bucket, srv.Endpoint)
	st, err := store.Open(t.Context(), "s3", []byte(settings), "alice@laptop")
	if err != nil {
		t.Fatal(err)
	}
	l, err := st.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := st.Dir("s/r/a").Held(t.Context()); err == nil || !strings.Contains(err.Error(), "alice@laptop") {
		t.Errorf("the holder is named: %v", err)
	}
	for _, bad := range []string{`{"bucket": "b", "secret_key": "x"}`, `{"prefix": "p"}`, `[]`} {
		if _, err := store.Open(t.Context(), "s3", []byte(bad), "x"); err == nil {
			t.Errorf("settings %s were accepted", bad)
		}
	}
	if _, err := store.Open(t.Context(), "gcs", nil, "x"); err == nil || !strings.Contains(err.Error(), "wasn't built with") {
		t.Errorf("an unknown kind: %v", err)
	}
}

// Unlock fences the holder before it frees the lock, so a run that takes the
// lock the moment it is free never meets the unlock's write.
func TestUnlockFencesBeforeItFreesTheLock(t *testing.T) {
	srv, bucket := setup(t)
	alice := machine(t, srv, bucket, "alice")
	var mu sync.Mutex
	var seen []string
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut || r.Method == http.MethodDelete {
			mu.Lock()
			seen = append(seen, r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			mu.Unlock()
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	bob, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := alice.Dir("s/r/a").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	mu.Lock()
	seen = nil
	mu.Unlock()
	if _, err := bob.Dir("s/r/a").(store.Unlocker).Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(seen, ", "); got != "PUT state.json, DELETE lock" {
		t.Errorf("requests: %s, want the state first and then the lock", got)
	}
}

// freezable is a client whose requests hang, as a store that has stopped
// answering, until the request is given up.
func freezable(frozen *atomic.Bool) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		if frozen.Load() {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

func within(t *testing.T, what string, max time.Duration, f func()) time.Duration {
	t.Helper()
	began := time.Now()
	f()
	took := time.Since(began)
	if took > max {
		t.Errorf("%s took %v, want under %v", what, took, max)
	}
	return took
}

// A store that stops answering delays the end of a run by a few seconds, not
// by a minute for each history line.
func TestFrozenStoreEndsQuickly(t *testing.T) {
	srv, bucket := setup(t)
	oldN, oldF := appendTimeout, failedTimeout
	// Every bound below is a fraction of appendTimeout, not a small number of
	// milliseconds. A line that finds the store failing takes about failedTimeout,
	// and one that doesn't takes appendTimeout, which are forty times apart: what a
	// bound proves is that a line ended in the first kind of time and not the second,
	// so it sits halfway (quick), and a busy machine that is a second late doesn't
	// turn one kind into the other.
	appendTimeout, failedTimeout = 4*time.Second, 100*time.Millisecond
	quick := appendTimeout / 2 // "a few seconds for the whole shutdown, not a minute a line"
	t.Cleanup(func() { appendTimeout, failedTimeout = oldN, oldF })
	var frozen atomic.Bool
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = freezable(&frozen)
	open := func() store.Store {
		st, err := New(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	appendTo := func(st store.Store, ctx context.Context) error {
		ap, err := st.Dir("s/r/a").Audit().Appender(ctx, "run")
		if err != nil {
			t.Fatal(err)
		}
		return ap.Append([]byte(`{"run_id":"run"}`))
	}

	// The first line that finds the store frozen waits the normal time; the
	// next ones, a moment.
	st := open()
	frozen.Store(true)
	ap, _ := st.Dir("s/r/a").Audit().Appender(t.Context(), "run")
	var err error
	if took := within(t, "the first line", appendTimeout+3*time.Second, func() { err = ap.Append([]byte("{}")) }); err == nil || took < appendTimeout*3/4 {
		t.Errorf("the first line: %v after %v", err, took)
	}
	within(t, "the second line", quick, func() { err = ap.Append([]byte("{}")) })
	if err == nil {
		t.Error("a line was written to a frozen store")
	}
	frozen.Store(false)

	// A run that was stopped by a signal writes its last lines briefly.
	st = open()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	frozen.Store(true)
	within(t, "a line of a stopped run", quick, func() { appendTo(st, stopped) })
	frozen.Store(false)

	// A run that lost its lock, which is often because the store is frozen.
	st = open()
	l, err := st.Dir("s/r/b").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	l.(*lease).lose()
	frozen.Store(true)
	within(t, "a line after the lock was lost", quick, func() { appendTo(st, t.Context()) })
	within(t, "closing the lease", quick, func() { l.Close() })
	frozen.Store(false)

	// A store that answers again gets its full time back: one slow write doesn't
	// shorten every later line of a program that keeps using the store.
	st = open()
	frozen.Store(false)
	st.(*s3Store).failing.Store(true)
	// A store that answers is not cut short by a failedTimeout that the test made as small as a
	// busy machine can pass: this line waits for the store to answer, as long as it takes.
	failedTimeout = time.Minute
	err = appendTo(st, t.Context())
	failedTimeout = 100 * time.Millisecond
	if err != nil {
		t.Fatal(err)
	}
	if st.(*s3Store).failing.Load() {
		t.Error("a line was written and the store is still thought to be failing")
	}

	// Closing a lease whose renewal is hanging doesn't wait for it, though the
	// lease has ten seconds yet to run, which is what the renewal may take.
	long := c
	long.TTL, long.Renew = 20*time.Second, 400*time.Millisecond
	st, err = New(t.Context(), long)
	if err != nil {
		t.Fatal(err)
	}
	l, err = st.Dir("s/r/c").Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	frozen.Store(true)
	time.Sleep(700 * time.Millisecond) // a renewal is in flight, hanging
	// The renewal may hang for ten seconds (the lease's TTL is twenty); closing is quick, not
	// that: halfway between the two is the bound.
	within(t, "closing a lease with a renewal in flight", 5*time.Second, func() { l.Close() })
	frozen.Store(false)
}

// A store that accepts the connection and never answers is said, soon.
func TestStoreThatNeverAnswers(t *testing.T) {
	srv, bucket := setup(t)
	old := contactTimeout
	contactTimeout = 300 * time.Millisecond
	t.Cleanup(func() { contactTimeout = old })
	var frozen atomic.Bool
	frozen.Store(true)
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = freezable(&frozen)
	var err error
	within(t, "opening a store that never answers", 2*time.Second, func() { _, err = New(t.Context(), c) })
	if err == nil || !strings.Contains(err.Error(), "didn't answer within 300ms") {
		t.Errorf("err = %v", err)
	}
	// A person's Ctrl-C is not a timeout.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := New(ctx, c); err == nil || strings.Contains(err.Error(), "didn't answer") {
		t.Errorf("a cancelled open: %v", err)
	}
}

func TestPrefixIsAFolder(t *testing.T) {
	srv, bucket := setup(t)
	for _, prefix := range []string{"../x", "a/../b", ".."} {
		c := testConfig(srv.Endpoint, bucket)
		c.Prefix = prefix
		if _, err := New(t.Context(), c); err == nil || !strings.Contains(err.Error(), `".."`) {
			t.Errorf("prefix %q: %v", prefix, err)
		}
	}
	c := testConfig(srv.Endpoint, bucket)
	c.Prefix = "a/b..c/.hidden"
	if _, err := New(t.Context(), c); err != nil {
		t.Errorf("a prefix with dots in names: %v", err)
	}
}

// Ctrl-C cuts short a history line that is already waiting for the store: it
// gets a few seconds from the signal, not what was left of its minute.
func TestCtrlCCutsAWaitingLine(t *testing.T) {
	srv, bucket := setup(t)
	oldN, oldF := appendTimeout, failedTimeout
	appendTimeout, failedTimeout = 20*time.Second, 200*time.Millisecond
	t.Cleanup(func() { appendTimeout, failedTimeout = oldN, oldF })
	var frozen atomic.Bool
	c := testConfig(srv.Endpoint, bucket)
	c.HTTPClient = freezable(&frozen)
	st, err := New(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	run, ctrlC := context.WithCancel(t.Context())
	ap, err := st.Dir("s/r/a").Audit().Appender(run, "run")
	if err != nil {
		t.Fatal(err)
	}
	frozen.Store(true)
	done := make(chan error, 1)
	go func() { done <- ap.Append([]byte("{}")) }()
	time.Sleep(300 * time.Millisecond) // the line is waiting
	cancelled := time.Now()
	ctrlC()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a line was written to a frozen store")
		}
		// The line ends about failedTimeout (200 ms) after Ctrl-C, and would end after
		// appendTimeout (20 s) without it: the bound is between them, ten times the
		// first, so a busy machine that is a second late is not taken for the second.
		if took := time.Since(cancelled); took > 10*failedTimeout {
			t.Errorf("the line ended %v after Ctrl-C", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the line was still waiting 5 s after Ctrl-C")
	}
	// What the product does next: the line that failed set `failing`, so the first
	// write after it gets only the short window (failedTimeout), not appendTimeout,
	// and a write that succeeds ends that. The step above has shown the window is
	// short (200 ms); this one is about a store that answers again, so the window is
	// made long and its previous one over, rather than leaving a healthy PUT to a
	// real server to race 200 ms on a machine that is busy.
	frozen.Store(false)
	failedTimeout = 5 * time.Second
	st.(*s3Store).cutoff.Store(time.Now().Add(-time.Minute).UnixNano())
	ap2, _ := st.Dir("s/r/b").Audit().Appender(t.Context(), "run")
	if err := ap2.Append([]byte("{}")); err != nil {
		t.Errorf("a healthy line after the failed one: %v", err)
	}
	if st.(*s3Store).failing.Load() {
		t.Error("a line was written and the store is still thought to be failing")
	}

	// Without Ctrl-C a line keeps its time: a store that is slow, not frozen, is not
	// given up on at failedTimeout. A store of its own, which has failed nothing.
	failedTimeout = 200 * time.Millisecond
	c2 := testConfig(srv.Endpoint, bucket)
	c2.HTTPClient = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		time.Sleep(3 * failedTimeout) // slower than the short window, far inside appendTimeout
		return http.DefaultTransport.RoundTrip(r)
	})}
	slow, err := New(t.Context(), c2)
	if err != nil {
		t.Fatal(err)
	}
	ap3, _ := slow.Dir("s/r/c").Audit().Appender(t.Context(), "run")
	if err := ap3.Append([]byte("{}")); err != nil {
		t.Errorf("a slow line: %v", err)
	}
}
