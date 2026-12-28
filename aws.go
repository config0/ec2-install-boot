package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type bucket struct {
	name   string
	client *s3.Client
}

func newBucket(cfg aws.Config, name string) bucket {
	return bucket{name, s3.NewFromConfig(cfg, func(o *s3.Options) {
		// Objects written by other tools often have no checksum. That is not worth a warning on every read.
		o.DisableLogOutputChecksumValidationSkipped = true
	})}
}

// object is one version of a file in the bucket, or the fact that there is none.
type object struct {
	data     []byte
	found    bool
	etag     string
	modified time.Time
}

func (b bucket) read(ctx context.Context, key string) (object, error) {
	out, err := b.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &b.name, Key: &key})
	var missing *types.NoSuchKey
	if errors.As(err, &missing) {
		return object{}, nil
	}
	if err != nil {
		return object{}, fmt.Errorf("read s3://%s/%s: %w", b.name, key, err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return object{}, fmt.Errorf("read s3://%s/%s: %w", b.name, key, err)
	}
	return object{data: data, found: true, etag: aws.ToString(out.ETag), modified: aws.ToTime(out.LastModified)}, nil
}

func (b bucket) get(ctx context.Context, key string) (data []byte, found bool, err error) {
	o, err := b.read(ctx, key)
	return o.data, o.found, err
}

// entry is one object in a listing.
type entry struct {
	key      string
	size     *int64
	modified time.Time
	etag     string
}

func (b bucket) list(ctx context.Context, prefix string) ([]entry, error) {
	return b.listObjects(ctx, prefix, false)
}

// Membership checks and forget include folder markers created by the S3 console.
func (b bucket) listObjects(ctx context.Context, prefix string, includeFolders bool) ([]entry, error) {
	var entries []entry
	pages := s3.NewListObjectsV2Paginator(b.client, &s3.ListObjectsV2Input{Bucket: &b.name, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list s3://%s/%s: %w", b.name, prefix, err)
		}
		for _, o := range page.Contents {
			// The S3 console makes an object with this name for each folder.
			if includeFolders || !strings.HasSuffix(*o.Key, "/") {
				entries = append(entries, entry{
					key: *o.Key, size: o.Size, modified: aws.ToTime(o.LastModified), etag: aws.ToString(o.ETag),
				})
			}
		}
	}
	return entries, nil
}

// put writes an object. With over it writes only over that version, or only if there is still no
// object, so that two operators cannot undo each other.
func (b bucket) put(ctx context.Context, key string, data []byte, over *object) error {
	in := &s3.PutObjectInput{Bucket: &b.name, Key: &key, Body: bytes.NewReader(data)}
	switch {
	case over != nil && over.found:
		in.IfMatch = &over.etag
	case over != nil:
		in.IfNoneMatch = aws.String("*")
	}
	_, err := b.client.PutObject(ctx, in)
	var response *smithyhttp.ResponseError
	if over != nil && errors.As(err, &response) {
		status := response.HTTPStatusCode()
		// 404: the object that was read is gone. If there was none, it is the bucket that does not exist.
		if status == http.StatusPreconditionFailed || status == http.StatusConflict || status == http.StatusNotFound && over.found {
			return changedError(key)
		}
	}
	if err != nil {
		return fmt.Errorf("write s3://%s/%s: %w", b.name, key, err)
	}
	return nil
}

// changedError is the key of an object that is not what it was when it was read.
type changedError string

func (key changedError) Error() string {
	return "somebody else changed " + string(key) + " at the same time. Nothing was written: run the command again"
}

func (b bucket) deleteObject(ctx context.Context, in *s3.DeleteObjectInput) error {
	_, err := b.client.DeleteObject(ctx, in)
	return err
}

func (b bucket) deleteIfMatch(ctx context.Context, key, etag string) error {
	in := &s3.DeleteObjectInput{Bucket: &b.name, Key: &key, IfMatch: &etag}
	if err := b.deleteObject(ctx, in); err != nil {
		var response *smithyhttp.ResponseError
		if errors.As(err, &response) {
			status := response.HTTPStatusCode()
			if status == http.StatusPreconditionFailed || status == http.StatusConflict {
				return changedError(key)
			}
		}
		return fmt.Errorf("delete s3://%s/%s: %w", b.name, key, err)
	}
	return nil
}

// thisInstance is what the metadata service says about the instance this program runs on.
type thisInstance struct {
	id     string
	bucket bucket
}

// openThisInstance takes the credentials from the instance role, and the bucket from the tags.
// ponytail: the bucket must be in the region of the instance. S3 answers with a redirect error if not.
func openThisInstance(ctx context.Context) (thisInstance, error) {
	var t thisInstance
	cfg, err := config.LoadDefaultConfig(ctx, config.WithEC2IMDSRegion())
	if err != nil {
		return t, err
	}
	metadata := imds.NewFromConfig(cfg)
	if t.id, _, err = readMetadata(ctx, metadata, "instance-id"); err != nil {
		return t, err
	}
	if !strings.HasPrefix(t.id, "i-") || len(t.id) == 2 || strings.ContainsAny(t.id, "/ \t") || sanitizeSelfOutput(t.id) != t.id {
		return t, errors.New("the instance metadata has no valid instance-id")
	}
	name, found, err := readMetadata(ctx, metadata, "tags/instance/ec2-install-boot-bucket")
	if err != nil {
		return t, err
	}
	if !found || name == "" {
		return t, errors.New("the instance metadata has no tag ec2-install-boot-bucket: set the tag, and allow tags in instance metadata")
	}
	t.bucket = newBucket(cfg, name)
	return t, nil
}

func readMetadata(ctx context.Context, c *imds.Client, path string) (value string, found bool, err error) {
	out, err := c.GetMetadata(ctx, &imds.GetMetadataInput{Path: path})
	var response *smithyhttp.ResponseError
	if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read instance metadata %s: %w", path, err)
	}
	defer out.Content.Close()
	data, err := io.ReadAll(out.Content)
	if err != nil {
		return "", false, fmt.Errorf("read instance metadata %s: %w", path, err)
	}
	return string(data), true, nil
}
