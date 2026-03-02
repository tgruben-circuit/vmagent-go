package vm

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// SnapshotStoreConfig holds configuration for creating a SnapshotStore.
type SnapshotStoreConfig struct {
	Backend       string // "local" or "s3"
	LocalPath     string // default "/tmp/agent-snapshots"
	S3Bucket      string
	S3Prefix      string // default "snapshots/"
	S3Region      string
	S3EndpointURL string
}

// SnapshotStore is the interface for snapshot storage backends.
type SnapshotStore interface {
	Upload(ctx context.Context, agentID, snapshotID, localDir string) error
	Download(ctx context.Context, agentID, snapshotID, localDir string) error
	Exists(ctx context.Context, agentID, snapshotID string) (bool, error)
	List(ctx context.Context, agentID string) ([]string, error)
	Delete(ctx context.Context, agentID, snapshotID string) error
}

// ---------------------------------------------------------------------------
// LocalSnapshotStore
// ---------------------------------------------------------------------------

// LocalSnapshotStore stores snapshots on the local filesystem.
// Layout: {basePath}/{agentID}/{snapshotID}/{files...}
type LocalSnapshotStore struct {
	basePath string
}

func newLocalSnapshotStore(basePath string) (*LocalSnapshotStore, error) {
	if basePath == "" {
		basePath = "/tmp/agent-snapshots"
	}
	if err := os.MkdirAll(basePath, 0o755); err != nil {
		return nil, fmt.Errorf("create base path: %w", err)
	}
	return &LocalSnapshotStore{basePath: basePath}, nil
}

func (s *LocalSnapshotStore) storePath(agentID, snapshotID string) string {
	return filepath.Join(s.basePath, agentID, snapshotID)
}

func (s *LocalSnapshotStore) Upload(_ context.Context, agentID, snapshotID, localDir string) error {
	dst := s.storePath(agentID, snapshotID)
	// Remove existing snapshot directory if present.
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("remove existing snapshot dir: %w", err)
	}
	if err := copyDir(localDir, dst); err != nil {
		return fmt.Errorf("upload snapshot: %w", err)
	}
	slog.Info("uploaded snapshot", "snapshot_id", snapshotID, "dst", dst)
	return nil
}

func (s *LocalSnapshotStore) Download(_ context.Context, agentID, snapshotID, localDir string) error {
	src := s.storePath(agentID, snapshotID)
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return fmt.Errorf("snapshot %s not found in store", snapshotID)
	}
	if err := os.RemoveAll(localDir); err != nil {
		return fmt.Errorf("remove existing local dir: %w", err)
	}
	if err := copyDir(src, localDir); err != nil {
		return fmt.Errorf("download snapshot: %w", err)
	}
	slog.Info("downloaded snapshot", "snapshot_id", snapshotID, "dst", localDir)
	return nil
}

func (s *LocalSnapshotStore) Exists(_ context.Context, agentID, snapshotID string) (bool, error) {
	_, err := os.Stat(s.storePath(agentID, snapshotID))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *LocalSnapshotStore) List(_ context.Context, agentID string) ([]string, error) {
	agentDir := filepath.Join(s.basePath, agentID)
	entries, err := os.ReadDir(agentDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *LocalSnapshotStore) Delete(_ context.Context, agentID, snapshotID string) error {
	dir := s.storePath(agentID, snapshotID)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("delete snapshot: %w", err)
	}
	slog.Info("deleted snapshot", "snapshot_id", snapshotID)
	return nil
}

// copyDir recursively copies src to dst using filepath.Walk.
func copyDir(src, dst string) error {
	src = filepath.Clean(src)
	dst = filepath.Clean(dst)

	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// ---------------------------------------------------------------------------
// S3SnapshotStore
// ---------------------------------------------------------------------------

// S3SnapshotStore stores snapshots in S3-compatible object storage.
// Key layout: {prefix}{agentID}/{snapshotID}/{filename}
type S3SnapshotStore struct {
	client *s3.Client
	bucket string
	prefix string
}

func newS3SnapshotStore(ctx context.Context, bucket, prefix, region, endpointURL string) (*S3SnapshotStore, error) {
	if bucket == "" {
		return nil, fmt.Errorf("s3_bucket is required for S3 backend")
	}
	if prefix == "" {
		prefix = "snapshots/"
	}
	// Ensure prefix ends with exactly one "/".
	prefix = strings.TrimRight(prefix, "/") + "/"

	cfg, err := config.LoadDefaultConfig(ctx, func(o *config.LoadOptions) error {
		if region != "" {
			o.Region = region
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}

	var opts []func(*s3.Options)
	if endpointURL != "" {
		opts = append(opts, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(endpointURL)
			o.UsePathStyle = true
		})
	}
	client := s3.NewFromConfig(cfg, opts...)

	// Ensure bucket exists (useful for MinIO testing).
	_, err = client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	if err != nil {
		_, createErr := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
		if createErr != nil {
			slog.Warn("could not create S3 bucket", "bucket", bucket, "err", createErr)
		} else {
			slog.Info("created S3 bucket", "bucket", bucket)
		}
	}

	return &S3SnapshotStore{
		client: client,
		bucket: bucket,
		prefix: prefix,
	}, nil
}

func (s *S3SnapshotStore) key(agentID, snapshotID, filename string) string {
	return s.prefix + agentID + "/" + snapshotID + "/" + filename
}

func (s *S3SnapshotStore) Upload(ctx context.Context, agentID, snapshotID, localDir string) error {
	entries, err := os.ReadDir(localDir)
	if err != nil {
		return fmt.Errorf("read local dir: %w", err)
	}
	var count int
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(localDir, e.Name())
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}
		key := s.key(agentID, snapshotID, e.Name())
		_, putErr := s.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(s.bucket),
			Key:    aws.String(key),
			Body:   f,
		})
		f.Close()
		if putErr != nil {
			return fmt.Errorf("put object %s: %w", key, putErr)
		}
		count++
	}
	slog.Info("uploaded snapshot to S3", "snapshot_id", snapshotID, "files", count)
	return nil
}

func (s *S3SnapshotStore) Download(ctx context.Context, agentID, snapshotID, localDir string) error {
	prefix := s.prefix + agentID + "/" + snapshotID + "/"
	resp, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(prefix),
	})
	if err != nil {
		return fmt.Errorf("list objects: %w", err)
	}
	if len(resp.Contents) == 0 {
		return fmt.Errorf("snapshot %s not found in s3://%s/%s", snapshotID, s.bucket, prefix)
	}

	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return fmt.Errorf("create local dir: %w", err)
	}

	var count int
	for _, obj := range resp.Contents {
		key := aws.ToString(obj.Key)
		parts := strings.Split(key, "/")
		filename := parts[len(parts)-1]
		if filename == "" {
			continue
		}

		getResp, err := s.client.GetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(s.bucket),
			Key:    aws.String(key),
		})
		if err != nil {
			return fmt.Errorf("get object %s: %w", key, err)
		}

		dstPath := filepath.Join(localDir, filename)
		f, err := os.Create(dstPath)
		if err != nil {
			getResp.Body.Close()
			return fmt.Errorf("create %s: %w", dstPath, err)
		}
		_, copyErr := io.Copy(f, getResp.Body)
		getResp.Body.Close()
		f.Close()
		if copyErr != nil {
			return fmt.Errorf("write %s: %w", dstPath, copyErr)
		}
		count++
	}
	slog.Info("downloaded snapshot from S3", "snapshot_id", snapshotID, "files", count)
	return nil
}

func (s *S3SnapshotStore) Exists(ctx context.Context, agentID, snapshotID string) (bool, error) {
	prefix := s.prefix + agentID + "/" + snapshotID + "/"
	maxKeys := int32(1)
	resp, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:  aws.String(s.bucket),
		Prefix:  aws.String(prefix),
		MaxKeys: &maxKeys,
	})
	if err != nil {
		return false, fmt.Errorf("list objects: %w", err)
	}
	return len(resp.Contents) > 0, nil
}

func (s *S3SnapshotStore) List(ctx context.Context, agentID string) ([]string, error) {
	prefix := s.prefix + agentID + "/"
	delimiter := "/"
	resp, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:    aws.String(s.bucket),
		Prefix:    aws.String(prefix),
		Delimiter: aws.String(delimiter),
	})
	if err != nil {
		return nil, fmt.Errorf("list objects: %w", err)
	}

	var ids []string
	for _, cp := range resp.CommonPrefixes {
		p := aws.ToString(cp.Prefix)
		p = strings.TrimRight(p, "/")
		parts := strings.Split(p, "/")
		ids = append(ids, parts[len(parts)-1])
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *S3SnapshotStore) Delete(ctx context.Context, agentID, snapshotID string) error {
	prefix := s.prefix + agentID + "/" + snapshotID + "/"
	resp, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(prefix),
	})
	if err != nil {
		return fmt.Errorf("list objects for delete: %w", err)
	}
	if len(resp.Contents) == 0 {
		return nil
	}

	objects := make([]types.ObjectIdentifier, len(resp.Contents))
	for i, obj := range resp.Contents {
		objects[i] = types.ObjectIdentifier{Key: obj.Key}
	}
	_, err = s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(s.bucket),
		Delete: &types.Delete{Objects: objects},
	})
	if err != nil {
		return fmt.Errorf("delete objects: %w", err)
	}
	slog.Info("deleted snapshot from S3", "snapshot_id", snapshotID, "objects", len(objects))
	return nil
}

// ---------------------------------------------------------------------------
// Factory
// ---------------------------------------------------------------------------

// NewSnapshotStore creates a SnapshotStore based on the config backend.
func NewSnapshotStore(cfg SnapshotStoreConfig) (SnapshotStore, error) {
	switch cfg.Backend {
	case "s3":
		return newS3SnapshotStore(
			context.Background(),
			cfg.S3Bucket,
			cfg.S3Prefix,
			cfg.S3Region,
			cfg.S3EndpointURL,
		)
	case "local", "":
		return newLocalSnapshotStore(cfg.LocalPath)
	default:
		return nil, fmt.Errorf("unknown snapshot store backend: %q", cfg.Backend)
	}
}
