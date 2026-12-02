//go:build integration

package recovery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
)

const bucket = "molotalk-recovery"

type environment struct {
	name, root, secret, mediaSecret, dsn, endpoint string
	db                                             *sql.DB
	objects                                        *s3.Client
}

func token(t *testing.T) string {
	t.Helper()
	return hex.EncodeToString(randBytes(t))
}

func randBytes(t *testing.T) []byte {
	t.Helper()
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		t.Fatal("generate recovery identity")
	}
	return value
}

func (e environment) compose(ctx context.Context, args ...string) *exec.Cmd {
	flags := []string{"compose", "--project-directory", e.root, "--env-file", filepath.Join(e.root, ".env.example"),
		"-p", e.name, "-f", filepath.Join(e.root, "deploy/docker-compose.yml"),
		"-f", filepath.Join(e.root, "deploy/recovery/compose.override.yml")}
	cmd := exec.CommandContext(ctx, "docker", append(flags, args...)...)
	cmd.Env = append(os.Environ(), "POSTGRES_DB=recovery", "POSTGRES_USER=recovery",
		"POSTGRES_PASSWORD="+e.secret, "MINIO_ROOT_USER=recovery", "MINIO_ROOT_PASSWORD="+e.secret,
		"MINIO_BUCKET="+bucket, "MEDIA_S3_ACCESS_KEY=recovery-media",
		"MEDIA_S3_SECRET_KEY="+e.mediaSecret, "MINIO_S3_PORT=9000", "MEDIA_WEB_ORIGIN=https://localhost")
	return cmd
}

func projectEmpty(ctx context.Context, project string) error {
	for _, args := range [][]string{{"ps", "-aq"}, {"network", "ls", "-q"}, {"volume", "ls", "-q"}} {
		args = append(args, "--filter", "label=com.docker.compose.project="+project)
		found, err := exec.CommandContext(ctx, "docker", args...).Output()
		if err != nil {
			return errors.New("inspect Docker project ownership")
		}
		if len(strings.TrimSpace(string(found))) > 0 {
			return errors.New("Docker project already has resources")
		}
	}
	return nil
}

func startEnvironment(t *testing.T, side string) *environment {
	t.Helper()
	ctx := t.Context()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal("locate project root")
	}
	e := &environment{name: "molotalk-recovery-" + side + "-" + token(t), root: root, secret: token(t), mediaSecret: token(t)}
	if err := projectEmpty(ctx, e.name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := e.compose(ctx, "down", "--volumes").Run(); err != nil {
			t.Error("remove recovery project")
		}
		if err := projectEmpty(ctx, e.name); err != nil {
			t.Error(err)
		}
	})
	if err := e.compose(ctx, "up", "-d", "--wait", "--wait-timeout", "120", "postgres", "minio").Run(); err != nil {
		t.Fatal("start recovery PostgreSQL and MinIO")
	}
	if err := e.compose(ctx, "run", "--rm", "--no-deps", "minio-init").Run(); err != nil {
		t.Fatal("initialize private recovery bucket")
	}
	port := func(service, containerPort string) string {
		output, err := e.compose(ctx, "port", service, containerPort).Output()
		address := strings.TrimSpace(string(output))
		if err != nil || !strings.HasPrefix(address, "127.0.0.1:") {
			t.Fatalf("resolve local port for %s", service)
		}
		return address
	}
	e.dsn = fmt.Sprintf("postgres://recovery:%s@%s/recovery?sslmode=disable", e.secret, port("postgres", "5432"))
	e.endpoint = "http://" + port("minio", "9000")
	e.db, err = migrations.Open(ctx, e.dsn)
	if err != nil {
		t.Fatal("connect to recovery PostgreSQL")
	}
	t.Cleanup(func() { e.db.Close() })
	e.objects = s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &e.endpoint, UsePathStyle: true,
		Credentials:                credentials.NewStaticCredentialsProvider("recovery", e.secret, ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return e
}

func (e environment) schema(ctx context.Context) (int, error) {
	var schema int
	err := e.db.QueryRowContext(ctx, "SELECT max(version_id) FROM goose_db_version WHERE is_applied").Scan(&schema)
	return schema, err
}

func (e environment) postgresMajor(ctx context.Context) (int, error) {
	var major int
	err := e.db.QueryRowContext(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&major)
	return major, err
}

func (e environment) backup(ctx context.Context, dir string) error {
	version, err := e.postgresMajor(ctx)
	if err != nil {
		return errors.New("read source PostgreSQL version")
	}
	schema, err := e.schema(ctx)
	if err != nil {
		return errors.New("read source schema version")
	}
	data := snapshot{Source: e.name, Postgres: version, Schema: schema, CapturedAt: time.Now().UTC()}
	// This fixture has no public application ingress. All fixture writers have stopped.
	cmd := e.compose(ctx, "exec", "-T", "postgres", "pg_dump", "-U", "recovery", "-Fc", "recovery")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("open PostgreSQL dump stream")
	}
	if err := cmd.Start(); err != nil {
		return errors.New("start PostgreSQL dump")
	}
	data.DumpSHA, err = writeCopy(filepath.Join(dir, dumpName), pipe)
	if err != nil {
		_ = pipe.Close()
		_ = cmd.Process.Kill()
	}
	if err := errors.Join(err, cmd.Wait()); err != nil {
		return errors.New("copy PostgreSQL dump")
	}
	data.Objects, err = saveObjects(ctx, e.objects, bucket, dir)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return errors.New("encode snapshot manifest")
	}
	return os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0600)
}

func (e environment) restore(ctx context.Context, dir string) error {
	version, err := e.postgresMajor(ctx)
	if err != nil {
		return errors.New("read target PostgreSQL version")
	}
	data, err := readSnapshot(dir, e.name, version)
	if err != nil {
		return err
	}

	var nonempty bool
	err = e.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_class c
	    JOIN pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname='public') OR EXISTS (
	    SELECT 1 FROM pg_namespace WHERE nspname != 'public' AND nspname != 'information_schema' AND nspname NOT LIKE 'pg_%')`).Scan(&nonempty)
	if err != nil || nonempty {
		return errors.New("target database is not empty")
	}
	objects, err := e.objects.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), MaxKeys: aws.Int32(1)})
	if err != nil || len(objects.Contents) != 0 {
		return errors.New("target bucket is not empty")
	}
	dump, err := os.Open(filepath.Join(dir, dumpName))
	if err != nil {
		return errors.New("open PostgreSQL dump")
	}
	defer dump.Close()
	cmd := e.compose(ctx, "exec", "-T", "postgres", "pg_restore", "-U", "recovery",
		"--single-transaction", "--exit-on-error", "--no-owner", "--no-privileges", "-d", "recovery")
	cmd.Stdin = dump
	if err := cmd.Run(); err != nil {
		return errors.New("restore PostgreSQL dump")
	}
	schema, err := e.schema(ctx)
	if err != nil || schema != data.Schema {
		return errors.New("restored PostgreSQL schema differs from snapshot")
	}
	return restoreObjects(ctx, e.objects, bucket, dir, data.Objects)
}

func corruptDump(dir string) error {
	file, err := os.OpenFile(filepath.Join(dir, dumpName), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, "damaged snapshot")
	return errors.Join(err, file.Close())
}
