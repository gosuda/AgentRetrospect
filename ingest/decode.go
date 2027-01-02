package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/gosuda/AgentRetrospect/core"
)

type DecodeFunc func(r io.Reader, filePath string, emit func(core.Event) error) error

var nativeDecoders = map[string]DecodeFunc{
	"codex":    decodeCodex,
	"claude":   decodeClaude,
	"cursor":   decodeCursor,
	"agy":      decodeAgy,
	"omp":      decodeOMP,
	"opencode": decodeOpenCode,
}

func SupportedSources() []string {
	return slices.Sorted(maps.Keys(nativeDecoders))
}

// newJSONDecoder strips any Windows PowerShell UTF-8 BOM prefix before decoding.
func newJSONDecoder(r io.Reader) *json.Decoder {
	in := bufio.NewReader(r)
	if prefix, err := in.Peek(3); err == nil && string(prefix) == "\ufeff" {
		_, _ = in.Discard(3)
	}
	return json.NewDecoder(in)
}

func Decode(source, format, filePath string, r io.Reader) ([]core.Event, error) {
	if !core.ValidSource(source) {
		return nil, errors.New("invalid source name")
	}
	var fn DecodeFunc
	switch format {
	case "", "auto":
		fn = nativeDecoders[source]
		if fn == nil {
			fn = func(in io.Reader, _ string, emit func(core.Event) error) error {
				return decodeJSONL(source, in, emit)
			}
		}
	case "jsonl":
		fn = func(in io.Reader, _ string, emit func(core.Event) error) error {
			return decodeJSONL(source, in, emit)
		}
	default:
		return nil, errors.New("format must be auto or jsonl")
	}

	var events []core.Event
	err := fn(r, filePath, func(e core.Event) error {
		if e.Clock == "" {
			if format == "jsonl" {
				e.Clock = "provided"
			} else {
				e.Clock = "native"
			}
		}
		events = append(events, e)
		return nil
	})
	return events, err
}

func DecodeFile(source, format, path string) ([]core.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Decode(source, format, path, f)
}
