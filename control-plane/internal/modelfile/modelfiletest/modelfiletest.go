// Package modelfiletest builds the headers of model files for tests: a GGUF byte by byte, and the
// JSON header of a safetensors checkpoint.
//
// They are built rather than checked in as blobs: the point of the tests that read them is the
// LAYOUT (where the next key starts after a value of each type), and a blob proves that one file
// parses while hiding which rule made it parse.
package modelfiletest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
)

// The GGUF v3 metadata value types this package can write, by their number in the spec.
const (
	TypeUint32  uint32 = 4
	TypeFloat32 uint32 = 6
	TypeString  uint32 = 8
	TypeArray   uint32 = 9
	TypeUint64  uint32 = 10
)

// KV is one metadata entry: the key (string), the value type (uint32), and the value (int for
// scalars, string for strings, Array for arrays).
type KV = [3]any

// Array is the value of an entry of TypeArray.
type Array struct {
	Elem   uint32
	Values []any
}

// GGUF is a whole header holding these entries.
func GGUF(t testing.TB, version uint32, kvs []KV) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("GGUF")
	_ = binary.Write(&b, binary.LittleEndian, version)
	_ = binary.Write(&b, binary.LittleEndian, uint64(7)) // tensor count: skipped, any value
	_ = binary.Write(&b, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		str(&b, kv[0].(string))
		typ := kv[1].(uint32)
		_ = binary.Write(&b, binary.LittleEndian, typ)
		value(t, &b, typ, kv[2])
	}
	return b.Bytes()
}

func str(b *bytes.Buffer, s string) {
	_ = binary.Write(b, binary.LittleEndian, uint64(len(s)))
	b.WriteString(s)
}

func value(t testing.TB, b *bytes.Buffer, typ uint32, v any) {
	t.Helper()
	switch typ {
	case TypeString:
		str(b, v.(string))
	case TypeUint32:
		_ = binary.Write(b, binary.LittleEndian, uint32(v.(int)))
	case TypeUint64:
		_ = binary.Write(b, binary.LittleEndian, uint64(v.(int)))
	case TypeFloat32:
		_ = binary.Write(b, binary.LittleEndian, float32(1.5))
	case TypeArray:
		a := v.(Array)
		_ = binary.Write(b, binary.LittleEndian, a.Elem)
		_ = binary.Write(b, binary.LittleEndian, uint64(len(a.Values)))
		for _, e := range a.Values {
			value(t, b, a.Elem, e)
		}
	default:
		t.Fatalf("fixture does not know how to write type %d", typ)
	}
}

// Qwen2Header is the shape measured on qwen2.5-coder-1.5b-instruct-q4_k_m.gguf: no declared
// key/value length, so the geometry has to be derived.
func Qwen2Header(t testing.TB) []byte {
	return GGUF(t, 3, []KV{
		{"general.architecture", TypeString, "qwen2"},
		{"general.name", TypeString, "Qwen2.5 Coder 1.5B Instruct"},
		{"qwen2.context_length", TypeUint32, 32768},
		{"qwen2.embedding_length", TypeUint32, 1536},
		{"qwen2.block_count", TypeUint32, 28},
		{"qwen2.attention.head_count", TypeUint32, 12},
		{"qwen2.attention.head_count_kv", TypeUint32, 2},
		{"tokenizer.ggml.tokens", TypeArray, Array{TypeString, []any{"a", "bb", "ccc"}}},
	})
}

// Qwen35Header is a hybrid model: only every fourth layer attends in full, and one layer is an MTP
// head. A reader that misses either modifier prices its cache several times too high.
func Qwen35Header(t testing.TB) []byte {
	return GGUF(t, 3, []KV{
		{"general.architecture", TypeString, "qwen35"},
		{"qwen35.block_count", TypeUint32, 65},
		{"qwen35.context_length", TypeUint32, 262144},
		{"qwen35.attention.head_count_kv", TypeUint32, 4},
		{"qwen35.attention.key_length", TypeUint32, 256},
		{"qwen35.attention.value_length", TypeUint32, 256},
		{"qwen35.nextn_predict_layers", TypeUint32, 1},
		{"qwen35.full_attention_interval", TypeUint32, 4},
	})
}

// Safetensors builds a file prefix the way the format does: an 8-byte little-endian
// header length, then that many bytes of JSON. The body is left out — the point of the format
// is that the header is readable without it.
func Safetensors(t testing.TB, names []string) []byte {
	t.Helper()
	obj := map[string]any{"__metadata__": map[string]string{"format": "pt"}}
	for _, n := range names {
		obj[n] = map[string]any{"dtype": "F16", "shape": []int{2, 2}, "data_offsets": []int{0, 8}}
	}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	out := make([]byte, 8, 8+len(b))
	binary.LittleEndian.PutUint64(out, uint64(len(b)))
	return append(out, b...)
}
