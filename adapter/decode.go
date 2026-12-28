// Package adapter converts opt-in source files to the public v1 stream.
// Analysis and storage never need to know which readers are installed.
package adapter

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"

	"github.com/gosuda/AgentRetrospect/action"
)

// Windows PowerShell may prepend a UTF-8 byte-order mark to piped JSON.
func decoder(r io.Reader) *json.Decoder {
	in := bufio.NewReader(r)
	if prefix, err := in.Peek(3); err == nil && string(prefix) == "\ufeff" {
		_, _ = in.Discard(3)
	}
	return json.NewDecoder(in)
}

func Decode(source, format string, r io.Reader, emit func(action.Event) error) error {
	switch format {
	case "jsonl":
		return JSONL(r, emit)
	case "auto":
		switch source {
		case "claude":
			return Claude(r, emit)
		case "cursor":
			return Cursor(r, emit)
		case "omp":
			return OMP(r, emit)
		case "agy":
			return Agy(r, emit)
		case "codex":
			return Codex(r, emit)
		case "opencode":
			return OpenCode(r, emit)
		default:
			return JSONL(r, emit)
		}
	default:
		return errors.New("format must be auto or jsonl")
	}
}
