package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const dumpName = "postgres.dump"

type snapshot struct {
	Source     string
	Schema     int
	Postgres   int
	CapturedAt time.Time
	DumpSHA    string
	Objects    []object
}

type object struct {
	Key, SHA, ContentType, CacheControl, ContentDisposition string
	Metadata                                                map[string]string
}

func objectPath(dir string, index int) string {
	return filepath.Join(dir, "object-"+strconv.Itoa(index))
}

func writeCopy(path string, src io.Reader) (string, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, hash), src)
	return hex.EncodeToString(hash.Sum(nil)), errors.Join(err, file.Close())
}

func digest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	return hex.EncodeToString(hash.Sum(nil)), err
}

func readSnapshot(dir, target string, postgres int) (snapshot, error) {
	var data snapshot
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return data, errors.New("read snapshot manifest")
	}
	if err := json.Unmarshal(raw, &data); err != nil || data.Source == "" || data.Schema < 1 || data.CapturedAt.IsZero() {
		return data, errors.New("invalid snapshot manifest")
	}
	if data.Source == target || data.Postgres != postgres {
		return data, errors.New("snapshot source or PostgreSQL version is incompatible with target")
	}
	sum, err := digest(filepath.Join(dir, dumpName))
	if err != nil || sum != data.DumpSHA {
		return data, errors.New("PostgreSQL dump checksum mismatch")
	}
	keys := make(map[string]bool, len(data.Objects))
	for i, item := range data.Objects {
		sum, err := digest(objectPath(dir, i))
		if err != nil || sum != item.SHA || item.Key == "" || keys[item.Key] {
			return data, fmt.Errorf("object %d failed manifest verification", i)
		}
		keys[item.Key] = true
	}
	return data, nil
}

func saveObjects(ctx context.Context, client *s3.Client, bucket, dir string) ([]object, error) {
	var objects []object
	pages := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: &bucket})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, errors.New("list source objects")
		}
		for _, entry := range page.Contents {
			data, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: entry.Key})
			if err != nil {
				return nil, errors.New("read source object")
			}
			sum, err := writeCopy(objectPath(dir, len(objects)), data.Body)
			if err := errors.Join(err, data.Body.Close()); err != nil {
				return nil, errors.New("write object copy")
			}
			objects = append(objects, object{
				Key: aws.ToString(entry.Key), SHA: sum, ContentType: aws.ToString(data.ContentType),
				CacheControl: aws.ToString(data.CacheControl), ContentDisposition: aws.ToString(data.ContentDisposition),
				Metadata: data.Metadata,
			})
		}
	}
	return objects, nil
}

func restoreObjects(ctx context.Context, client *s3.Client, bucket, dir string, items []object) error {
	for i, item := range items {
		file, err := os.Open(objectPath(dir, i))
		if err != nil {
			return fmt.Errorf("open object copy %d", i)
		}
		_, err = client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: &bucket, Key: &item.Key, Body: file, Metadata: item.Metadata,
			ContentType: optionalHeader(item.ContentType), CacheControl: optionalHeader(item.CacheControl),
			ContentDisposition: optionalHeader(item.ContentDisposition),
		})
		if err := errors.Join(err, file.Close()); err != nil {
			return fmt.Errorf("restore object %d", i)
		}
	}
	return nil
}

func optionalHeader(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
