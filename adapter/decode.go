// Package adapter converts opt-in source files to the public v1 stream.
// Analysis and storage never need to know which readers are installed.
package adapter

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"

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

type DecodeFunc func(io.Reader, func(action.Event) error, *Diagnostics) error

type Adapter struct {
	Decode     DecodeFunc `json:"-"`
	Resumable  bool       `json:"incremental"`
	Timestamps string     `json:"timestamps"`
	Usage      bool       `json:"usage"`
	Model      bool       `json:"model"`
	Branching  bool       `json:"branching"`
	StableIDs  string     `json:"stable_ids"`
}

var adapters = map[string]Adapter{
	"claude":    {Decode: decodeClaude, Timestamps: "native", Model: true, Branching: true, StableIDs: "native"},
	"cursor":    {Decode: decodeCursor, Timestamps: "mixed", Model: true, StableIDs: "mixed"},
	"codex":     {Decode: decodeCodex, Timestamps: "native", Usage: true, Model: true, Branching: true, StableIDs: "mixed"},
	"agy":       {Decode: decodeAgy, Timestamps: "native", Usage: true, Model: true, StableIDs: "derived"},
	"omp":       {Decode: decodeOMP, Timestamps: "native", Usage: true, Model: true, Branching: true, StableIDs: "native"},
	"opencode":  {Decode: decodeOpenCode, Timestamps: "native", Usage: true, Model: true, Branching: true, StableIDs: "native"},
	"webjjonku": {Decode: decodeWebJjonku, Timestamps: "native", StableIDs: "derived"},
}

func Names() []string { return slices.Sorted(maps.Keys(adapters)) }

func Resolve(source, format string) (Adapter, error) {
	if format == "auto" {
		if a, ok := adapters[source]; ok {
			return a, nil
		}
	} else if format != "jsonl" {
		return Adapter{}, errors.New("format must be auto or jsonl")
	}
	return Adapter{Decode: decodeJSONL, Resumable: true, Timestamps: "provided", Usage: true, Model: true, StableIDs: "provided"}, nil
}

type Diagnostics struct {
	Records  int      `json:"records"`
	Ignored  int      `json:"ignored"`
	Partial  int      `json:"partial"`
	Unknown  int      `json:"unknown"`
	Emitted  int      `json:"emitted"`
	Warnings []string `json:"warnings"`
}

func (d *Diagnostics) record(unknown bool) {
	d.Records++
	if unknown {
		d.Unknown++
	}
}

func Decode(source, format string, r io.Reader, emit func(action.Event) error) error {
	_, err := Inspect(source, format, r, emit)
	return err
}

func Inspect(source, format string, r io.Reader, emit func(action.Event) error) (Diagnostics, error) {
	a, err := Resolve(source, format)
	if err != nil {
		return Diagnostics{}, err
	}
	d := Diagnostics{Warnings: []string{}}
	messages := 0
	err = a.Decode(r, func(e action.Event) error {
		if !a.Resumable && e.TimeOrigin == "" {
			e.TimeOrigin = "native"
		}
		if !a.Resumable && e.IDOrigin == "" {
			e.IDOrigin = "native"
		}
		if e.Type != action.UsageOnly {
			messages++
		}
		d.Emitted++
		return emit(e)
	}, &d)
	d.Ignored = d.Records - d.Unknown - d.Emitted
	if d.Unknown > 0 || d.Partial > 0 {
		d.Warnings = append(d.Warnings, "Unrecognized records or message layouts detected")
	}
	if messages == 0 && d.Records > 0 {
		d.Warnings = append(d.Warnings, "No visible messages extracted")
	}
	return d, err
}
