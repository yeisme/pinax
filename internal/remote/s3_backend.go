package remote

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"

	"github.com/yeisme/s3kit"
)

func init() {
	Register("s3", func(ctx context.Context, endpoint string) (BlobStore, error) {
		bucket, prefix, opts, err := parseS3Endpoint(endpoint)
		if err != nil {
			return nil, err
		}
		return NewS3BackendWithOptions(ctx, bucket, prefix, opts)
	})
}

type S3BackendOptions struct {
	EndpointURL         string
	Region              string
	Profile             string
	PathStyle           bool
	PathMode            string
	API                 string
	CredentialsProvider s3kit.CredentialsProvider
}

func parseS3Endpoint(endpoint string) (string, string, S3BackendOptions, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", "", S3BackendOptions{}, err
	}
	q := u.Query()
	ep := strings.TrimSpace(q.Get("endpoint"))
	return u.Host, strings.TrimPrefix(u.Path, "/"), S3BackendOptions{
		EndpointURL: ep, Region: strings.TrimSpace(q.Get("region")), Profile: strings.TrimSpace(q.Get("profile")),
		PathMode: strings.TrimSpace(q.Get("path")), API: strings.TrimSpace(q.Get("api")), PathStyle: s3PathStyleFromQuery(ep, q),
	}, nil
}

func s3PathStyleFromQuery(endpointURL string, q url.Values) bool {
	switch strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("addressing_style"), q.Get("path")))) {
	case "virtual", "virtual-hosted", "virtual_hosted", "host", "hosted":
		return false
	case "path", "path-style", "path_style", "on", "true":
		return true
	}
	if strings.EqualFold(q.Get("path_style"), "true") {
		return true
	}
	return defaultS3PathStyle(endpointURL)
}

func defaultS3PathStyle(endpointURL string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpointURL))
	return ep != "" && !strings.Contains(ep, ".myqcloud.com") && !strings.Contains(ep, ".myqcloud.com.cn")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type S3Backend struct {
	bucket  string
	prefix  string
	options S3BackendOptions

	mu     sync.Mutex
	client *s3kit.Client
}

// NewS3BackendWithOptions constructs a lazy S3Backend; S3 client resolution
// happens on first S3 operation so non-S3 paths never touch credentials or shared config.
func NewS3BackendWithOptions(_ context.Context, bucket string, prefix string, options S3BackendOptions) (*S3Backend, error) {
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return &S3Backend{bucket: bucket, prefix: prefix, options: options}, nil
}

func (s *S3Backend) getClient(_ context.Context) (*s3kit.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		return s.client, nil
	}
	ps := s.options.PathStyle
	s.client = s3kit.NewClient(s3kit.ClientOptions{
		Endpoint:    s.options.EndpointURL,
		Region:      s.options.Region,
		Bucket:      s.bucket,
		Profile:     s.options.Profile,
		PathStyle:   &ps,
		Credentials: s.options.CredentialsProvider,
	})
	return s.client, nil
}

func (s *S3Backend) SupportsConditionalWrites() bool { return true }

func isS3Conflict(err error) bool {
	if s3kit.IsPreconditionFailed(err) {
		return true
	}
	var se *s3kit.Error
	if errors.As(err, &se) {
		return se.Kind == s3kit.ErrorKindConflict || se.Code == "PreconditionFailed" || se.Code == "ConditionalRequestConflict"
	}
	return false
}

func (s *S3Backend) Get(ctx context.Context, key string) ([]byte, string, error) {
	client, err := s.getClient(ctx)
	if err != nil {
		return nil, "", err
	}
	data, out, err := client.GetObjectBytes(ctx, s.bucket, s.prefix+key)
	if err != nil {
		if s3kit.IsNotFound(err) {
			return nil, "", ErrObjectNotFound
		}
		return nil, "", err
	}
	return data, out.ETag, nil
}

func (s *S3Backend) Put(ctx context.Context, key string, data []byte, baseRev string) (string, error) {
	client, err := s.getClient(ctx)
	if err != nil {
		return "", err
	}
	in := s3kit.PutObjectInput{Bucket: s.bucket, Key: s.prefix + key, Body: data}
	if baseRev == CreateIfAbsentRevision {
		in.IfNoneMatch = "*"
	} else if baseRev != "" {
		in.IfMatch = "\"" + baseRev + "\""
	}
	out, err := client.PutObject(ctx, in)
	if err != nil {
		if isS3Conflict(err) {
			return "", ErrConflict
		}
		return "", err
	}
	return out.ETag, nil
}

func (s *S3Backend) Stat(ctx context.Context, key string) (string, error) {
	client, err := s.getClient(ctx)
	if err != nil {
		return "", err
	}
	out, err := client.HeadObject(ctx, s3kit.HeadObjectInput{Bucket: s.bucket, Key: s.prefix + key})
	if err != nil {
		if s3kit.IsNotFound(err) {
			return "", ErrObjectNotFound
		}
		return "", err
	}
	return out.ETag, nil
}

func (s *S3Backend) Delete(ctx context.Context, key string) error {
	client, err := s.getClient(ctx)
	if err != nil {
		return err
	}
	return client.DeleteObject(ctx, s.bucket, s.prefix+key)
}

func (s *S3Backend) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	client, err := s.getClient(ctx)
	if err != nil {
		return nil, err
	}
	var objects []ObjectInfo
	var token string
	for {
		page, err := client.ListObjectsV2(ctx, s3kit.ListObjectsV2Input{
			Bucket:            s.bucket,
			Prefix:            s.prefix + prefix,
			ContinuationToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Objects {
			if obj.Key == "" {
				continue
			}
			objects = append(objects, ObjectInfo{
				Key:          strings.TrimPrefix(obj.Key, s.prefix),
				Size:         obj.Size,
				Revision:     obj.ETag,
				LastModified: obj.LastModified,
			})
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		token = page.NextContinuationToken
	}
	return objects, nil
}

func (s *S3Backend) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.Stat(ctx, key)
	if errors.Is(err, ErrObjectNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s *S3Backend) BatchStat(ctx context.Context, keys []string) (map[string]string, error) {
	res := make(map[string]string, len(keys))
	for _, k := range keys {
		if rev, err := s.Stat(ctx, k); err == nil {
			res[k] = rev
		}
	}
	return res, nil
}
