package wasabistorage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// These tests run the real AWS client over a scripted HTTP transport. The
// client's own retries and cleanup are invisible to a fake of its interface.

var errReplyLost = errors.New("connection reset by peer")

// scriptedProvider answers each request with the first matching reply and
// records the requests it saw, named by describe.
type scriptedProvider struct {
	t     *testing.T
	reply func(name string, request *http.Request) (*http.Response, error)
	seen  []string
}

func (p *scriptedProvider) Do(request *http.Request) (*http.Response, error) {
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	if request.Body != nil {
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			return nil, err
		}
	}
	name := describe(request)
	p.seen = append(p.seen, name)
	return p.reply(name, request)
}

// describe names a request by its S3 operation.
func describe(request *http.Request) string {
	query := request.URL.Query()
	switch {
	case request.Header.Get("X-Amz-Copy-Source") != "":
		return "copy"
	case query.Has("uploads"):
		return "start upload"
	case query.Has("partNumber"):
		return "part " + query.Get("partNumber")
	case query.Has("uploadId") && request.Method == http.MethodDelete:
		return "abort " + query.Get("uploadId")
	case query.Has("uploadId"):
		return "complete"
	}
	return strings.ToLower(request.Method)
}

func (p *scriptedProvider) count(name string) int {
	total := 0
	for _, seen := range p.seen {
		if seen == name {
			total++
		}
	}
	return total
}

func (p *scriptedProvider) adapter() *Adapter {
	p.t.Helper()
	impl, err := newAdapter(testConfig(), testProtocolVersion, testCredentials{}, func(region, endpoint, access, secret string) s3Client {
		real := newS3Client(region, endpoint, access, secret).(*s3.Client)
		return s3.New(real.Options(), func(options *s3.Options) { options.HTTPClient = p })
	})
	if err != nil {
		p.t.Fatal(err)
	}
	return impl
}

func httpReply(status int, body string, headers ...string) (*http.Response, error) {
	response := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
	for i := 0; i+1 < len(headers); i += 2 {
		response.Header.Set(headers[i], headers[i+1])
	}
	return response, nil
}

// TestCopyWithoutAReplyIsSentOnce loses or refuses the reply to a copy. Each
// copy that is sent again can create another object version that no record
// names, so the controller must decide what happens next.
func TestCopyWithoutAReplyIsSentOnce(t *testing.T) {
	const content = "world backup"
	for name, answer := range map[string]func() (*http.Response, error){
		"reply lost":     func() (*http.Response, error) { return nil, errReplyLost },
		"server error":   func() (*http.Response, error) { return httpReply(500, "") },
		"provider busy":  func() (*http.Response, error) { return httpReply(503, "<Error><Code>SlowDown</Code></Error>") },
		"error after OK": func() (*http.Response, error) { return httpReply(200, "<Error><Code>InternalError</Code></Error>") },
	} {
		t.Run(name, func(t *testing.T) {
			provider := &scriptedProvider{t: t}
			provider.reply = func(operation string, request *http.Request) (*http.Response, error) {
				switch {
				case operation == "copy":
					return answer()
				case strings.HasSuffix(request.URL.Path, "/copy.tar"):
					return httpReply(404, "")
				}
				response, err := httpReply(200, "", "X-Amz-Version-Id", "v1", "Content-Length", fmt.Sprint(len(content)))
				response.ContentLength = int64(len(content))
				return response, err
			}
			input := CopyInput{SourceRef: testRef("server/world.tar", "v1"), Destination: testRef("server/copy.tar", "").objectTarget,
				ExpectedSizeBytes: int64(len(content)), ExpectedChecksum: checksumOf(content)}
			response, err := provider.adapter().Invoke(context.Background(), requestFor("storage.object.copy", input, futureDeadline(), "", 0))
			storageR3Failed(t, response, err, "Wasabi server-side copy failed", true)
			storageR3Equal(t, "copies sent", provider.count("copy"), 1)
		})
	}
}

// TestDeleteMayBeSentAgain loses the first reply to a delete. The request names
// one version, which can only ever be removed once, so repeating it is safe.
func TestDeleteMayBeSentAgain(t *testing.T) {
	provider := &scriptedProvider{t: t}
	provider.reply = func(operation string, request *http.Request) (*http.Response, error) {
		if version := request.URL.Query().Get("versionId"); version != "v1" {
			t.Errorf("%s names version %q, want v1", operation, version)
		}
		switch {
		case operation == "delete" && provider.count("delete") == 1:
			return nil, errReplyLost
		case operation == "delete":
			return httpReply(204, "")
		case provider.count("delete") > 0:
			return httpReply(404, "")
		}
		return httpReply(200, "", "X-Amz-Version-Id", "v1")
	}
	response, err := provider.adapter().Invoke(context.Background(),
		requestFor("storage.object.delete", DeleteInput{ObjectRef: testRef("server/old.tar", "v1")}, futureDeadline(), "", 0))
	if err != nil || !strings.Contains(string(response.Result.Output), `"state":"absent"`) {
		t.Fatalf("delete = %s, %v; want absent", response.Result.Output, err)
	}
	storageR3Equal(t, "deletes sent", provider.count("delete"), 2)
}

// TestFailedMultipartUploadRemovesItsParts fails an upload after its first
// part is stored. Stored parts cost money and no record names them, so they
// are removed even when the upload's own time has run out.
func TestFailedMultipartUploadRemovesItsParts(t *testing.T) {
	for _, test := range []struct {
		name    string
		failing string
		expire  bool
		aborted int // status that answers the first abort
		aborts  int
	}{
		{"part refused", "part 2", false, 204, 1},
		{"time ran out", "part 2", true, 204, 1},
		{"completion unclear", "complete", false, 204, 1},
		{"first abort fails", "part 2", true, 500, 2},
		{"upload never started", "start upload", false, 204, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			provider := &scriptedProvider{t: t}
			provider.reply = func(operation string, request *http.Request) (*http.Response, error) {
				if request.URL.Path != "/backups/server/world.tar" {
					t.Errorf("%s names %s, want the uploaded object", operation, request.URL.Path)
				}
				if strings.HasPrefix(operation, "abort") {
					requireCleanupLimit(t, request.Context())
				}
				switch {
				case operation == test.failing:
					if test.expire {
						cancel()
					}
					return nil, errReplyLost
				case operation == "start upload":
					return httpReply(200, "<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>")
				case operation == "abort upload-1" && provider.count(operation) == 1:
					return httpReply(test.aborted, "")
				case operation == "abort upload-1":
					return httpReply(204, "")
				}
				return httpReply(200, "", "ETag", `"part"`)
			}
			response, err := provider.adapter().Invoke(ctx, multipartRequest())
			storageR3Failed(t, response, err, "Wasabi upload failed", true)
			storageR3Equal(t, "failing request sent", provider.count(test.failing), 1)
			storageR3Equal(t, "aborts sent", provider.count("abort upload-1"), test.aborts)
		})
	}
}

// requireCleanupLimit checks that a provider that never answers cannot hold the
// adapter for more than 5 seconds.
func requireCleanupLimit(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline, limited := ctx.Deadline()
	if left := time.Until(deadline); !limited || left > 5*time.Second {
		t.Errorf("cleanup limited = %t with %s left, want at most 5s", limited, left)
	}
}

// multipartRequest uploads an object one byte larger than a single part.
func multipartRequest() adapter.InvokeRequest {
	content := make([]byte, minPartSize+1)
	input := PutInput{Target: storageR3Target("server/world.tar"), ExpectedSizeBytes: int64(len(content)), ExpectedChecksum: storageR3Checksum(content)}
	request := requestFor("storage.object.put", input, futureDeadline(), "controller_to_adapter", int64(len(content)))
	request.Params.RequestContext.SetStreamSources(map[string]io.ReadCloser{testTransferID(): io.NopCloser(bytes.NewReader(content))})
	return request
}

func futureDeadline() time.Time { return time.Now().Add(time.Minute) }

// TestRedirectsAreNotFollowed answers every request with a redirect to another
// host. Following it would send a signed request to a host that the profile does not
// name, and take that host's answer for Wasabi's.
func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	defer other.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		http.Redirect(w, request, other.URL+request.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer provider.Close()
	client := newS3Client("us-west-1", provider.URL, "test-access-key", "test-secret-key")
	bucket, key := aws.String("backups"), aws.String("server/world.tar")
	for name, send := range map[string]func() error{
		"read": func() error {
			_, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: bucket, Key: key})
			return err
		},
		"copy": func() error {
			_, err := client.CopyObject(t.Context(), &s3.CopyObjectInput{Bucket: bucket, Key: key, CopySource: aws.String("backups/a")}, sendOnce)
			return err
		},
		"delete": func() error {
			_, err := client.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: bucket, Key: key, VersionId: aws.String("v1")})
			return err
		},
	} {
		elsewhere = 0
		if err := send(); err == nil {
			t.Errorf("%s through a redirect succeeded", name)
		}
		if elsewhere != 0 {
			t.Errorf("%s reached the other host %d times", name, elsewhere)
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// TestClientUsesTheDefaultTransport protects the controller's own tests, which
// replace the default client to keep backup tests off the network. Those tests
// run only on Linux, so this one fails everywhere.
func TestClientUsesTheDefaultTransport(t *testing.T) {
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	sent := 0
	http.DefaultClient = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		sent++
		return httpReply(200, "")
	})}
	client := newS3Client("us-west-1", "https://unreachable.invalid", "test-access-key", "test-secret-key")
	if _, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: aws.String("backups"), Key: aws.String("a")}); err != nil {
		t.Fatal(err)
	}
	storageR3Equal(t, "requests through the replaced client", sent, 1)
}
