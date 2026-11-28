// Package s3store keeps a tool's state, lock and run history in an S3 bucket,
// so a team shares them: two operators can't run one action against one
// target at once, and each sees the other's runs. It works with AWS S3 and with
// servers that speak its API, such as MinIO, Cloudflare R2 and versitygw.
//
// A tool turns it on by importing this package and giving the cli its
// [New]; tools that don't import it download none of the AWS SDK.
//
// Under the prefix, a Dir with key k keeps these objects:
//
//	k/lock                                  who holds the lock, and until when
//	k/state.json                            a line naming the lease that wrote it, then the state --resume continues
//	k/audit/yyyy/mm/dd/<time>-<run>-<id>.jsonl   the audit lines of one invocation
//
// S3 can't append, so each invocation of a run keeps its own audit object and
// writes it again whole after each line; the lines that were written stay
// when the run dies. The date in a name lets the runs command read the newest
// days first and stop, instead of listing a whole history.
//
// The lock is a lease, made with a conditional write that only one of any
// number of runs can win. Its holder renews it by writing it again, every
// [Config.Renew] (30 seconds), and stops, ending the run, when its last renewal
// began more than half the [Config.TTL] (2 minutes, so a minute) ago, however
// its renewals are going. A holder that dies stops renewing. Another run takes
// a lease over only when the lock object is older than TTL plus [Config.Grace]
// (30 seconds), by the server's clock, so no machine's clock matters, with a
// conditional write on the version it saw. State is written on the version the
// holder last saw, and a run that takes the lock writes it again at once, so a
// holder that was only slow, or asleep, finds its writes refused (store.ErrLost)
// instead of landing over the new holder's. A machine that sleeps longer than the
// minute ends its run, and --resume continues it.
//
// Credentials come from the AWS SDK's default chain, unless [Config] gives
// them.
package s3store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"encoding/json/v2"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/TheLoomLabs/zoidberg/store"
)

// Config says where the store is.
type Config struct {
	// Bucket and Prefix: the objects are under Prefix/ in Bucket.
	Bucket, Prefix string
	// Region is the bucket's, when the SDK's own settings don't say.
	Region string
	// Endpoint is the URL of a server that isn't AWS; PathStyle puts the
	// bucket in the path instead of the host name, as MinIO and most others need.
	Endpoint  string
	PathStyle bool
	// Credentials, when set, replace the SDK's default chain.
	Credentials aws.CredentialsProvider
	// TTL is the lease's lifetime (2 minutes), Renew how often its holder
	// renews it (30 seconds, and at most TTL/4), and Grace the time past the
	// TTL that others wait for the server's clock before taking a lease
	// over (30 seconds), for the little that a renewal can be late.
	TTL, Renew, Grace time.Duration
	// HTTPClient, when set, makes the requests: for a proxy, or a test.
	HTTPClient *http.Client
	// Who names the holder of a lock for the people it keeps out: by default
	// the user, host and process.
	Who string
}

// contactTimeout is how long the first request, which checks that the bucket
// can be reached, may take.
var contactTimeout = 30 * time.Second

// New opens the store, and checks that the bucket and prefix can be listed.
func New(ctx context.Context, c Config) (store.Store, error) {
	if c.Bucket == "" {
		return nil, errors.New("s3store: no bucket")
	}
	if slices.Contains(strings.Split(c.Prefix, "/"), "..") {
		return nil, fmt.Errorf("s3store: the prefix %q has \"..\" in it; a prefix is a folder name, not a path", c.Prefix)
	}
	var opts []func(*config.LoadOptions) error
	if c.Region != "" {
		opts = append(opts, config.WithRegion(c.Region))
	}
	if c.Credentials != nil {
		opts = append(opts, config.WithCredentialsProvider(c.Credentials))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("s3store: %w", err)
	}
	if cfg.Region == "" && c.Endpoint != "" {
		cfg.Region = "us-east-1" // a server of its own doesn't care, the signature needs one
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if c.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.Endpoint)
		}
		o.UsePathStyle = c.PathStyle
		if c.HTTPClient != nil {
			o.HTTPClient = c.HTTPClient
		}
		// Checksum trailers are not understood by every S3-compatible server.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	s := &s3Store{c: client, bucket: c.Bucket, ttl: c.TTL, renew: c.Renew, grace: c.Grace, who: c.Who}
	if p := strings.Trim(c.Prefix, "/"); p != "" {
		s.prefix = p + "/"
	}
	if s.ttl <= 0 {
		s.ttl = 2 * time.Minute
	}
	if s.renew <= 0 {
		s.renew = min(30*time.Second, s.ttl/4)
	}
	if s.grace <= 0 {
		s.grace = 30 * time.Second
	}
	if s.renew*4 > s.ttl {
		return nil, fmt.Errorf("s3store: renewing every %v is too seldom for a lease of %v: it must be at most a quarter of it", s.renew, s.ttl)
	}
	if s.who == "" {
		host, _ := os.Hostname()
		name := "someone"
		if u, err := user.Current(); err == nil {
			name = u.Username
		}
		s.who = fmt.Sprintf("%s@%s (process %d)", name, host, os.Getpid())
	}
	// A list under the prefix, as a policy that limits listing to it allows;
	// a HeadBucket has no prefix to allow.
	// A store that accepts the connection and never answers is said soon, to a
	// script as well as to a person who would press Ctrl-C.
	probe, cancel := context.WithTimeout(ctx, contactTimeout)
	defer cancel()
	if _, err := s.c.ListObjectsV2(probe, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &s.prefix, MaxKeys: aws.Int32(1)}); err != nil {
		if probe.Err() != nil && ctx.Err() == nil {
			return nil, fmt.Errorf("s3store: bucket %q: %w within %v", c.Bucket, store.ErrNotAnswering, contactTimeout)
		}
		return nil, fmt.Errorf("s3store: bucket %q: %w", c.Bucket, err)
	}
	return s, nil
}

type s3Store struct {
	c      *s3.Client
	bucket string
	prefix string // empty, or ends in "/"
	ttl    time.Duration
	renew  time.Duration
	grace  time.Duration
	who    string
	// failing is set when the store has not answered in time, or a lease was
	// lost: what is left to write waits only briefly, until a line is written.
	failing atomic.Bool
	// cutoff is when the short waits of that shutdown end (unix nanoseconds, 0
	// for none yet): they share one few seconds, not a few seconds each.
	cutoff atomic.Int64
}

// shortWait is how long a write may still wait when the store isn't answering
// or the run was stopped. The first to ask starts the clock, and every one
// after it gets what is left of it, so the history lines and the lease's
// release of a stopped run take failedTimeout together, not each.
//
// A window that ended a whole failedTimeout ago is over: a write after that
// starts a new one, so a store that has come back is tried again.
func (s *s3Store) shortWait() time.Duration {
	now := time.Now()
	for {
		c := s.cutoff.Load()
		if c != 0 && now.UnixNano() < c+int64(failedTimeout) {
			return max(time.Until(time.Unix(0, c)), 0)
		}
		if s.cutoff.CompareAndSwap(c, now.Add(failedTimeout).UnixNano()) {
			return failedTimeout
		}
	}
}

func (s *s3Store) Dir(key string) store.Dir {
	return &dir{s: s, key: key, base: s.prefix + strings.Trim(key, "/") + "/"}
}

// Keys finds the Dirs that have an audit log: the places under the prefix
// with an audit/ in them, looking at one level at a time so a long history
// is never listed.
func (s *s3Store) Keys(ctx context.Context, warn func(error)) ([]string, error) {
	var keys []string
	var walk func(prefix string, root bool) error
	walk = func(prefix string, root bool) error {
		subs, err := s.prefixes(ctx, prefix)
		if err != nil {
			return err
		}
		for _, p := range subs {
			name := strings.TrimSuffix(strings.TrimPrefix(p, prefix), "/")
			if name == "audit" {
				if !root {
					keys = append(keys, strings.TrimSuffix(strings.TrimPrefix(prefix, s.prefix), "/"))
				}
				continue
			}
			if err := walk(p, false); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				warn(fmt.Errorf("list s3://%s/%s: %w", s.bucket, p, err))
			}
		}
		return nil
	}
	if err := walk(s.prefix, true); err != nil {
		return nil, err
	}
	return keys, nil
}

// prefixes lists the "directories" directly under prefix, in order.
func (s *s3Store) prefixes(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	p := s3.NewListObjectsV2Paginator(s.c, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix, Delimiter: aws.String("/")})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, cp := range page.CommonPrefixes {
			out = append(out, *cp.Prefix)
		}
	}
	return out, nil
}

// objects lists the objects under prefix, in order, with their versions, until
// fn returns false.
func (s *s3Store) objects(ctx context.Context, prefix string, fn func(key, etag string) bool) error {
	p := s3.NewListObjectsV2Paginator(s.c, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: &prefix})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			if !fn(*o.Key, aws.ToString(o.ETag)) {
				return nil
			}
		}
	}
	return nil
}

// A condition on a write: the object must not exist (etag ""), or must be
// the version etag.
func (s *s3Store) put(ctx context.Context, key string, data []byte, etag string, mustNotExist bool) (string, error) {
	in := &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(data)}
	switch {
	case mustNotExist:
		in.IfNoneMatch = aws.String("*")
	case etag != "":
		in.IfMatch = aws.String(etag)
	}
	out, err := s.c.PutObject(ctx, in)
	if err != nil {
		return "", err
	}
	return aws.ToString(out.ETag), nil
}

// An object that was read, with the server's own time for it: when it was
// last written, and what the time was when it was read. Their difference is
// its age by the server's clock, which no machine's wrong clock can change.
type object struct {
	data     []byte
	etag     string
	modified time.Time
	serverAt time.Time
}

func (o object) age() time.Duration {
	at := o.serverAt
	if at.IsZero() {
		at = localNow() // a server that sends no Date
	}
	// Both are whole seconds, so an object written in the second the answer
	// is dated can be a little in its future.
	return max(at.Sub(o.modified), 0)
}

// localNow is this machine's clock, which only a server that sends no time makes
// anything depend on; a test moves it.
var localNow = time.Now

// serverDate stores the Date a response carries in dst.
func serverDate(dst *time.Time) func(*s3.Options) {
	return func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("serverDate",
				func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
					out, md, err := next.HandleDeserialize(ctx, in)
					if resp, ok := out.RawResponse.(*smithyhttp.Response); ok {
						if t, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
							*dst = t
						}
					}
					return out, md, err
				}), middleware.Before)
		})
	}
}

// getObject reads an object, or fails with store.ErrNotExist.
func (s *s3Store) getObject(ctx context.Context, key string) (object, error) {
	var o object
	out, err := s.c.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, serverDate(&o.serverAt))
	if err != nil {
		if isNotFound(err) {
			return o, store.ErrNotExist
		}
		return o, err
	}
	defer out.Body.Close()
	o.data, err = io.ReadAll(out.Body)
	o.etag, o.modified = aws.ToString(out.ETag), aws.ToTime(out.LastModified)
	return o, err
}

// get reads an object, or fails with store.ErrNotExist.
func (s *s3Store) get(ctx context.Context, key string) (data []byte, etag string, err error) {
	o, err := s.getObject(ctx, key)
	return o.data, o.etag, err
}

// putOwn is put for a write that may be retried after its first try landed
// and its answer was lost: the retry then fails the condition, because the
// object is the one it wrote. So a conflict is only one when the object isn't
// what was written.
func (s *s3Store) putOwn(ctx context.Context, key string, data []byte, etag string, mustNotExist bool) (string, error) {
	got, err := s.put(ctx, key, data, etag, mustNotExist)
	if !isConflict(err) {
		return got, err
	}
	if cur, gerr := s.getObject(ctx, key); gerr == nil && bytes.Equal(cur.data, data) {
		return cur.etag, nil
	}
	return "", err
}

// head is the version of an object, "" if there is none.
func (s *s3Store) head(ctx context.Context, key string) (string, error) {
	out, err := s.c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		if isNotFound(err) {
			return "", nil
		}
		return "", err
	}
	return aws.ToString(out.ETag), nil
}

func (s *s3Store) del(ctx context.Context, key, etag string) error {
	in := &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key}
	if etag != "" {
		in.IfMatch = aws.String(etag)
	}
	_, err := s.c.DeleteObject(ctx, in)
	return err
}

func status(err error) int {
	if re, ok := errors.AsType[*smithyhttp.ResponseError](err); ok {
		return re.HTTPStatusCode()
	}
	return 0
}

func isNotFound(err error) bool {
	if status(err) == http.StatusNotFound {
		return true
	}
	if ae, ok := errors.AsType[smithy.APIError](err); ok {
		return ae.ErrorCode() == "NoSuchKey" || ae.ErrorCode() == "NotFound"
	}
	return false
}

// isConflict is a conditional write that lost: the object isn't the version
// the writer saw, or someone else is writing it at this moment.
func isConflict(err error) bool {
	if status(err) == http.StatusPreconditionFailed || status(err) == http.StatusConflict {
		return true
	}
	if ae, ok := errors.AsType[smithy.APIError](err); ok {
		return ae.ErrorCode() == "PreconditionFailed" || ae.ErrorCode() == "ConditionalRequestConflict"
	}
	return false
}

func init() { store.Register("s3", open) }

// settingsFile is the targets file's state.s3 object. The reference page of
// the targets file lists each field, and a test holds it to this type.
type settingsFile struct {
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	Region    string `json:"region"`
	Endpoint  string `json:"endpoint"`
	PathStyle bool   `json:"path_style"`
}

// open is the registered Opener: the settings are the targets file's state.s3
// object. Credentials are never among them; they come from the SDK's chain.
func open(ctx context.Context, settings []byte, who string) (store.Store, error) {
	var c settingsFile
	if err := json.Unmarshal(settings, &c, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%w (it takes bucket, prefix, region, endpoint and path_style; credentials come from the AWS SDK's own chain: environment, profile, SSO or role)", err)
	}
	return New(ctx, Config{Bucket: c.Bucket, Prefix: c.Prefix, Region: c.Region, Endpoint: c.Endpoint, PathStyle: c.PathStyle, HTTPClient: httpClient,
		TTL: timings.ttl, Renew: timings.renew, Grace: timings.grace, Who: who})
}

// httpClient makes the requests of a store opened from settings, when a test
// sets it.
var httpClient *http.Client

// timings are the lease's, for a test to shorten; zero means the defaults.
var timings struct{ ttl, renew, grace time.Duration }
