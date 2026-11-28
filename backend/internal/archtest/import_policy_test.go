package archtest_test

import (
	"os"
	"path"
	"slices"
	"testing"
)

func TestServiceImportPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want []string
	}{
		{name: "allowed"},
		{
			name: "forbidden",
			want: []string{
				`auth/postgreshelpers/query.go imports "net/http" (network access); application dependencies must go through a port`,
				`auth/usecase/nested/query.go imports "github.com/MoloTeam/MoloTalk/backend/internal/chat/query" (direct dependency on another service); application dependencies must go through a port`,
				`auth/usecase/nested/query.go imports "github.com/MoloTeam/MoloTalk/backend/internal/auth/postgres" (direct dependency on an adapter); application dependencies must go through a port`,
				`auth/usecase/nested/query.go imports "github.com/jackc/pgx/v5/pgxpool" (direct dependency on infrastructure or transport); application dependencies must go through a port`,
				`auth/usecase/nested/query.go imports "connectrpc.com/connect/v2" (direct dependency on infrastructure or transport); application dependencies must go through a port`,
				`auth/usecase/nested/query.go imports "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1" (direct dependency on infrastructure or transport); application dependencies must go through a port`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := os.DirFS(path.Join("testdata/service-imports", tt.name))
			violations, err := findServiceImportViolations(root, "auth")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, violation := range violations {
				got = append(got, violation.String())
			}
			slices.Sort(got)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Errorf("violations = %q, want %q", got, tt.want)
			}
		})
	}
}
