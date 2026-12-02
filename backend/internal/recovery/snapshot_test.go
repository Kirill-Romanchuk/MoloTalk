package recovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSnapshotValidation(t *testing.T) {
	for _, tc := range []struct {
		name, target           string
		badDump, missingObject bool
		wantError              string
	}{
		{name: "intact", target: "target"},
		{name: "same project", target: "source", wantError: "incompatible with target"},
		{name: "damaged archive", target: "target", badDump: true, wantError: "dump checksum mismatch"},
		{name: "missing object", target: "target", missingObject: true, wantError: "object 0 failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dump := filepath.Join(dir, dumpName)
			dumpSHA, err := writeCopy(dump, strings.NewReader("dump"))
			if err != nil {
				t.Fatal(err)
			}
			objectSHA, err := writeCopy(objectPath(dir, 0), strings.NewReader("image"))
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(snapshot{
				Source: "source", Schema: 2, Postgres: 17, CapturedAt: time.Now(), DumpSHA: dumpSHA,
				Objects: []object{{Key: "avatars/test", SHA: objectSHA}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.badDump {
				if err := os.WriteFile(dump, []byte("altered"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missingObject {
				if err := os.Remove(objectPath(dir, 0)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readSnapshot(dir, tc.target, 17)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("got %v, want %q", err, tc.wantError)
				}
			} else if err != nil || got.Schema != 2 || len(got.Objects) != 1 {
				t.Fatalf("unexpected snapshot: %+v, %v", got, err)
			}
		})
	}
}
