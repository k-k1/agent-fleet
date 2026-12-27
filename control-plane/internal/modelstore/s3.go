package modelstore

// s3.go — AWS implementation of the object metadata port.

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/objstore"
)

// S3API is the part of the S3 client this package calls.
type S3API interface {
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// listPages bounds one listing. The CP task role's `s3:ListBucket` is already
// conditioned on the `llm/*` and `image/*` prefixes (60-engines.yaml), so the ceiling is not a
// permission but a memory one: a bucket that somehow grew a million objects must not turn one
// panel load into a million rows in the CP's heap. 20 pages is 20,000 objects against a measured
// bucket of under a hundred.
const listPages = 20

// S3Metadata is the MetadataPort over one S3 bucket.
type S3Metadata struct {
	bucket string
	api    S3API
}

func NewS3Metadata(bucket string, api S3API) *S3Metadata {
	return &S3Metadata{bucket: strings.TrimSpace(bucket), api: api}
}

func (a *S3Metadata) Stat(ctx context.Context, key string) ObjectMetadata {
	if a == nil || a.api == nil || a.bucket == "" {
		return ObjectMetadata{State: Unknown}
	}
	out, err := a.api.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(a.bucket), Key: aws.String(key), ChecksumMode: s3types.ChecksumModeEnabled,
	})
	if err == nil {
		return ObjectMetadata{
			State: Present, Bytes: aws.ToInt64(out.ContentLength),
			ChecksumSHA256: aws.ToString(out.ChecksumSHA256), VersionID: aws.ToString(out.VersionId),
		}
	}
	if objstore.NotFound(err) {
		return ObjectMetadata{State: Missing}
	}
	// AccessDenied, missing credentials, timeouts and every unclassified failure are unknown.
	// Treating an inability to ask as absence would offer a download that overwrites real bytes.
	return ObjectMetadata{State: Unknown}
}

// List pages through the prefix. Every failure is returned rather than classified: unlike
// HeadObject, where "the bucket says no such key" is an answer the catalogue needs, a listing
// that was refused has no honest partial form — half a ledger reads as "the rest is gone".
func (a *S3Metadata) List(ctx context.Context, prefix string) ([]Object, error) {
	if a == nil || a.api == nil || a.bucket == "" {
		return nil, ErrUnconfigured
	}
	var (
		out   []Object
		token *string
	)
	for page := 0; page < listPages; page++ {
		res, err := a.api.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(a.bucket), Prefix: aws.String(prefix), ContinuationToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, o := range res.Contents {
			key := aws.ToString(o.Key)
			if key == "" || strings.HasSuffix(key, "/") {
				// A zero-byte "directory" placeholder a console created. It is not an object
				// anybody can load, register or delete, so it is not a ledger row either.
				continue
			}
			obj := Object{Key: key, Bytes: aws.ToInt64(o.Size)}
			if o.LastModified != nil {
				obj.LastModified = *o.LastModified
			}
			out = append(out, obj)
		}
		if !aws.ToBool(res.IsTruncated) || aws.ToString(res.NextContinuationToken) == "" {
			return out, nil
		}
		token = res.NextContinuationToken
	}
	// Said out loud rather than silently truncated: a ledger missing its tail is one an operator
	// would act on, and the act ("nothing declares this, delete it") is irreversible.
	return out, fmt.Errorf("the bucket lists more than %d objects under %q", listPages*1000, prefix)
}

// Prefix asks for the first n bytes with a ranged GetObject.
//
// No new permission: the CP task role already carries `s3:GetObject` on `llm/*` and `image/*`
// (deploy/aws/ecs/cfn/60-engines.yaml) — it is what HeadObject is allowed by — so this reads what
// the deployment could already read, and nothing outside those two prefixes is ever passed in.
//
// The LimitReader is not belt-and-braces: a server that ignores the Range answers 200 with a
// checkpoint of several gigabytes behind it, and the caller asked for a megabyte.
func (a *S3Metadata) Prefix(ctx context.Context, key string, n int) ([]byte, error) {
	if a == nil || a.api == nil || a.bucket == "" {
		return nil, ErrUnconfigured
	}
	if n <= 0 {
		return nil, fmt.Errorf("s3: a prefix read of %d bytes answers nothing", n)
	}
	out, err := a.api.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(a.bucket), Key: aws.String(key),
		Range: aws.String(fmt.Sprintf("bytes=0-%d", n-1)),
	})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	return io.ReadAll(io.LimitReader(out.Body, int64(n)))
}
