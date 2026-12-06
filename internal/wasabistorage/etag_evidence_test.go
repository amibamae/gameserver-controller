package wasabistorage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestHeadKeepsProviderETagSeparateFromChecksumEvidence(t *testing.T) {
	path := filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "storage-etag-is-not-checksum.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			ETag             string `json:"provider_etag"`
			ExpectedChecksum string `json:"expected_checksum"`
		} `json:"input"`
		Expected struct {
			Verified bool `json:"verified"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	if vector.Expected.Verified || vector.Input.ETag == "" || vector.Input.ExpectedChecksum == "" {
		t.Fatal("the published fixture must describe an ETag without checksum evidence")
	}
	for name, tag := range map[string]string{"published opaque ETag": vector.Input.ETag, "digest-shaped ETag": vector.Input.ExpectedChecksum} {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(tag)
			if err != nil {
				t.Fatal(err)
			}
			test := storageR3HeadOutput{
				output: &s3.HeadObjectOutput{ETag: aws.String(tag)},
				want:   `{"object_ref":` + storageR3Ref + `},"object_state":"present","observed_at":"T","provider_etag":` + string(encoded) + "}",
			}
			test.run(t)
		})
	}
}
