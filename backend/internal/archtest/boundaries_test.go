package archtest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const backendModule = "github.com/MoloTeam/MoloTalk/backend"

var services = []string{"auth", "chat", "media", "presence", "gateway"}

// Адаптеры могут использовать инфраструктуру и порты своего модуля.
// Корни задаются для конкретного сервиса и включают его подпакеты.
var adapterPackages = []string{
	"auth/access",
	"auth/api",
	"auth/authrpc",
	"auth/password",
	"auth/postgres",
	"auth/refresh",
	"chat/chatrpc",
	"chat/postgres",
	"gateway/transport",
	"media/mediarpc",
	"media/postgres",
	"media/s3",
	"presence/redisstore",
}

// Инфраструктурные пакеты, которые прикладной и доменный код получает только
// через порты. Прямой импорт означал бы обход контракта.
var forbiddenImports = map[string]string{
	"database/sql": "database access",
	"net":          "network access",
	"net/http":     "network access",
	"os":           "filesystem access",
	"os/exec":      "process execution",
	"syscall":      "system calls",
}

var infrastructurePackages = []string{
	"database/sql/driver",
	"net/http",
	"buf.build/go/protovalidate",
	"connectrpc.com/connect",
	"github.com/aws/aws-sdk-go-v2",
	"github.com/aws/smithy-go",
	"github.com/golang-jwt/jwt",
	"github.com/jackc/pgx",
	"github.com/minio/minio-go",
	"github.com/nats-io/nats.go",
	"github.com/redis/go-redis",
	"golang.org/x/crypto/argon2",
	"google.golang.org/protobuf",
	backendModule + "/gen",
	backendModule + "/internal/platform/bootstrap",
	backendModule + "/internal/platform/httpclient",
	backendModule + "/internal/platform/migrations",
	backendModule + "/internal/platform/rpc",
}

type importViolation struct {
	file     string
	imported string
	reason   string
}

func TestServicePackagesReachInfrastructureThroughPorts(t *testing.T) {
	t.Parallel()

	root := os.DirFS("..")
	for _, service := range services {
		violations, err := findServiceImportViolations(root, service)
		if err != nil {
			t.Fatal(err)
		}
		for _, violation := range violations {
			t.Error(violation)
		}
	}
}

func TestCommandEntryPointsWireModules(t *testing.T) {
	t.Parallel()

	for _, service := range services {
		file := filepath.Join("..", "..", "cmd", service, "main.go")
		if !wiresModule(t, file, service) {
			t.Errorf("%s does not construct the %s module", file, service)
		}
	}
}

func TestCommandsListenWithTheSharedBootstrap(t *testing.T) {
	t.Parallel()

	root := os.DirFS("../..")
	for _, service := range services {
		file := path.Join("cmd", service, "main.go")
		imports, err := readImports(root, file)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, imported := range imports {
			if imported == backendModule+"/internal/platform/bootstrap" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s does not use the shared bootstrap", file)
		}
	}
}

func findServiceImportViolations(root fs.FS, service string) ([]importViolation, error) {
	var violations []importViolation
	foundSource := false
	err := fs.WalkDir(root, service, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if isAdapterPackage(file) || name == "testdata" || name == "vendor" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return fs.SkipDir
			}
			return nil
		}
		if path.Ext(file) != ".go" || strings.HasSuffix(file, "_test.go") {
			return nil
		}

		foundSource = true
		imports, err := readImports(root, file)
		if err != nil {
			return err
		}
		for _, imported := range imports {
			if reason := forbiddenImportReason(service, imported); reason != "" {
				violations = append(violations, importViolation{file: file, imported: imported, reason: reason})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !foundSource {
		return nil, fmt.Errorf("no application Go source files in %s", service)
	}
	return violations, nil
}

func (v importViolation) String() string {
	return fmt.Sprintf("%s imports %q (%s); application dependencies must go through a port", v.file, v.imported, v.reason)
}

func forbiddenImportReason(service, imported string) string {
	if reason := forbiddenImports[imported]; reason != "" {
		return reason
	}
	if localPackage, local := strings.CutPrefix(imported, backendModule+"/internal/"); local {
		if isAdapterPackage(localPackage) {
			return "direct dependency on an adapter"
		}
		for _, other := range services {
			if other != service && inPackageTree(localPackage, other) {
				return "direct dependency on another service"
			}
		}
	}
	for _, infrastructure := range infrastructurePackages {
		if inPackageTree(imported, infrastructure) {
			return "direct dependency on infrastructure or transport"
		}
	}
	return ""
}

func isAdapterPackage(pkg string) bool {
	for _, adapter := range adapterPackages {
		if inPackageTree(pkg, adapter) {
			return true
		}
	}
	return false
}

func inPackageTree(pkg, root string) bool {
	return pkg == root || strings.HasPrefix(pkg, root+"/")
}

func readImports(root fs.FS, file string) ([]string, error) {
	source, err := fs.ReadFile(root, file)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, parser.ImportsOnly)
	if err != nil {
		return nil, fmt.Errorf("parse imports: %w", err)
	}
	var paths []string
	for _, imported := range parsed.Imports {
		importPath, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read import in %s: %w", file, err)
		}
		paths = append(paths, importPath)
	}
	return paths, nil
}

func wiresModule(t *testing.T, file, service string) bool {
	t.Helper()

	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}

	packageName := ""
	for _, imported := range parsed.Imports {
		path := strings.Trim(imported.Path.Value, `"`)
		if strings.HasSuffix(path, "/internal/"+service) {
			packageName = service
			if imported.Name != nil {
				packageName = imported.Name.Name
			}
		}
	}
	if packageName == "" {
		return false
	}

	found := false
	ast.Inspect(parsed, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		identifier, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		if identifier.Name == packageName && selector.Sel.Name == "New" {
			found = true
		}
		return true
	})
	return found
}
