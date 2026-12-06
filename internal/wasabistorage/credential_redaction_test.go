package wasabistorage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Requirement L84 (protocol/adapters/README.md item 10, protocol/security.md):
// an adapter never logs or returns secret values. These tests resolve canary
// credentials and make every provider call fail with an error that echoes
// them, as a misbehaving endpoint or SDK message could, then check that no
// error or result carries either value.

const (
	canaryAccessKeyID     = "AKIACANARY7Q2W9E4R1T"
	canarySecretAccessKey = "canary-wasabi-secret-3f9c1d7e5b"
)

// canaryCredentials resolves the canary keys, or fails with an error that
// echoes the requested value when fail is set.
type canaryCredentials struct{ fail bool }

func (c canaryCredentials) WithCredential(reference string, use func([]byte) error) error {
	value := canarySecretAccessKey
	if strings.HasSuffix(reference, "access") {
		value = canaryAccessKeyID
	}
	if c.fail {
		return fmt.Errorf("credential %s holds %s but could not be read", reference, value)
	}
	return use([]byte(value))
}

// leakingProviderError is an S3 error whose message echoes both keys.
func leakingProviderError() error {
	return fmt.Errorf("provider: %w: request signed by %s with %s", codedError("AccessDenied"), canaryAccessKeyID, canarySecretAccessKey)
}

// canaryAdapter returns an adapter that resolves the canary credentials and
// records the access key its S3 client factory received.
func canaryAdapter(t *testing.T, credentials canaryCredentials, client s3Client, received *string) *Adapter {
	t.Helper()
	factory := func(_, _, access, _ string) s3Client {
		*received = access
		return client
	}
	impl, err := newAdapter(storageR3Config(nil), testProtocolVersion, credentials, factory)
	if err != nil {
		t.Fatal(err)
	}
	return impl
}

// requireNoCredential fails when the invocation's error or result contains
// either canary value.
func requireNoCredential(t *testing.T, response any, err error) {
	t.Helper()
	encoded, marshalErr := json.Marshal(response)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	text := string(encoded)
	if err != nil {
		text += "\n" + err.Error()
	}
	for _, canary := range []string{canaryAccessKeyID, canarySecretAccessKey} {
		if strings.Contains(text, canary) {
			t.Fatalf("credential %q leaked into the error or result:\n%s", canary, text)
		}
	}
}

func TestProviderErrorsNeverIncludeWasabiCredentials(t *testing.T) {
	leak := leakingProviderError()
	failedHead := func(c *wasabiR5Client) { c.heads = []wasabiR5Head{{err: leak}} }
	tests := []struct {
		capability string
		input      any
		script     func(*wasabiR5Client)
		calls      string
		// unknown is set for inspections, which report a provider failure as an
		// "unknown" observation instead of an error.
		unknown bool
	}{
		{"storage.object.head", HeadInput{ObjectRef: wasabiR5Ref(nil)}, failedHead, "HeadObject", false},
		{"storage.object.copy", wasabiR5Copy(nil), failedHead, "HeadObject", false},
		{"storage.object.delete", wasabiR5Delete(nil), failedHead, "HeadObject", false},
		{"storage.object.list", wasabiR5List(nil), func(c *wasabiR5Client) { c.listErr = leak }, "ListObjectsV2", false},
		{"storage.object.versioning.inspect", wasabiR5Versioning(nil), func(c *wasabiR5Client) { c.versioningErr = leak }, "GetBucketVersioning", true},
		{"storage.object.retention.inspect", wasabiR5Retention("version-1"), func(c *wasabiR5Client) {
			c.retentionErr, c.holdErr = leak, leak
		}, "GetObjectRetention", true},
	}
	for _, test := range tests {
		t.Run(test.capability, func(t *testing.T) {
			client := &wasabiR5Client{memoryS3: newProvider(nil)}
			test.script(client)
			var received string
			impl := canaryAdapter(t, canaryCredentials{}, client, &received)
			request := requestFor(test.capability, test.input, time.Now().Add(time.Minute), "", 0)
			response, err := impl.Invoke(context.Background(), request)

			if received != canaryAccessKeyID {
				t.Fatalf("S3 client factory received access key %q, want the canary", received)
			}
			if got := strings.Join(client.calls, " "); !strings.HasPrefix(got, test.calls) {
				t.Fatalf("S3 calls = %q, want them to start with %q so the leaking error is reached", got, test.calls)
			}
			requireProviderFailureReported(t, response, err, test.unknown)
			requireNoCredential(t, response, err)
		})
	}
}

func TestCredentialResolutionErrorsNeverIncludeWasabiCredentials(t *testing.T) {
	client := &wasabiR5Client{memoryS3: newProvider(nil)}
	var received string
	impl := canaryAdapter(t, canaryCredentials{fail: true}, client, &received)
	request := requestFor("storage.object.list", wasabiR5List(nil), time.Now().Add(time.Minute), "", 0)
	response, err := impl.Invoke(context.Background(), request)

	if err == nil || err.Error() != "Wasabi credentials are unavailable" {
		t.Fatalf("Invoke = %v, want %q", err, "Wasabi credentials are unavailable")
	}
	if received != "" || len(client.calls) != 0 {
		t.Fatalf("an S3 client was built (%q) or called (%v) without credentials", received, client.calls)
	}
	requireNoCredential(t, response, err)
}

// requireProviderFailureReported checks that the leaking provider error was
// reported: as an error, or for an inspection as an "unknown" observation.
func requireProviderFailureReported(t *testing.T, response adapter.InvokeResponse, err error, unknown bool) {
	t.Helper()
	if !unknown {
		if err == nil {
			t.Fatal("Invoke succeeded although the provider failed")
		}
		return
	}
	if err != nil {
		t.Fatalf("inspection failed with %v, want an unknown observation", err)
	}
	var output struct {
		State string `json:"state"`
	}
	if decodeErr := json.Unmarshal(response.Result.Output, &output); decodeErr != nil || output.State != "unknown" {
		t.Fatalf("inspection output %s, want state unknown", response.Result.Output)
	}
}
