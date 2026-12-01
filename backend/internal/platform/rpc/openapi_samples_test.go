package rpc_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// Регистрирует сообщения публичного контракта в protoregistry.GlobalTypes.
	_ "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
)

// openAPISample — строка таблицы образцов R06. Та же таблица проходит через
// опубликованную OpenAPI-схему в api/src/test/openapi-semantics.test.mjs.
type openAPISample struct {
	Name    string          `json:"name"`
	Message string          `json:"message"`
	JSON    json.RawMessage `json:"json"`
	Runtime bool            `json:"runtime"`
	Schema  bool            `json:"schema"`
	Note    string          `json:"note"`
}

type openAPISamples struct {
	Cases []openAPISample `json:"cases"`
}

// expandRepeats разворачивает {"$repeat": "s", "count": n} в строку s×n:
// длинные значения (4096 символов) не хранятся в таблице целиком.
func expandRepeats(t *testing.T, value any) any {
	t.Helper()

	switch typed := value.(type) {
	case map[string]any:
		if unit, ok := typed["$repeat"].(string); ok {
			count, err := typed["count"].(json.Number).Int64()
			if err != nil {
				t.Fatalf("repeat count: %v", err)
			}
			return strings.Repeat(unit, int(count))
		}
		for key, item := range typed {
			typed[key] = expandRepeats(t, item)
		}
		return typed
	case []any:
		for index, item := range typed {
			typed[index] = expandRepeats(t, item)
		}
		return typed
	default:
		return value
	}
}

func loadOpenAPISamples(t *testing.T) []openAPISample {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", "openapi-samples.json"))
	if err != nil {
		t.Fatalf("read samples: %v", err)
	}
	var samples openAPISamples
	if err := json.Unmarshal(data, &samples); err != nil {
		t.Fatalf("decode samples: %v", err)
	}
	return samples.Cases
}

// Вердикт runtime повторяет серверный путь: protojson с DiscardUnknown (как
// defaultValuesCodec), затем protovalidate до вызова прикладного метода.
func TestOpenAPISamplesMatchRuntimeValidation(t *testing.T) {
	t.Parallel()

	samples := loadOpenAPISamples(t)
	if len(samples) < 60 {
		t.Fatalf("sample table has %d cases, want at least 60", len(samples))
	}

	accepted, rejected, diverging := 0, 0, 0
	for _, sample := range samples {
		if sample.Runtime {
			accepted++
		} else {
			rejected++
		}
		if sample.Runtime != sample.Schema {
			diverging++
			if sample.Note == "" {
				t.Errorf("%s: schema and runtime differ without a note", sample.Name)
			}
		}

		t.Run(sample.Name, func(t *testing.T) {
			t.Parallel()

			messageType, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(sample.Message))
			if err != nil {
				t.Fatalf("message %s: %v", sample.Message, err)
			}

			decoder := json.NewDecoder(bytes.NewReader(sample.JSON))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err != nil {
				t.Fatalf("decode sample json: %v", err)
			}
			payload, err := json.Marshal(expandRepeats(t, value))
			if err != nil {
				t.Fatalf("encode sample json: %v", err)
			}

			message := messageType.New().Interface()
			err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(payload, message)
			if err == nil {
				err = protovalidate.Validate(message)
			}

			if got := err == nil; got != sample.Runtime {
				t.Fatalf("runtime accepted = %v (err = %v), table says %v", got, err, sample.Runtime)
			}
		})
	}

	if accepted == 0 || rejected == 0 || diverging == 0 {
		t.Fatalf("table must hold accepted, rejected and diverging samples: %d/%d/%d", accepted, rejected, diverging)
	}
}
