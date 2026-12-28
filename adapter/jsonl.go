package adapter

import (
	"errors"
	"fmt"
	"io"

	"github.com/gosuda/AgentRetrospect/action"
)

// JSONL accepts v1 events from any opt-in source without a built-in adapter.
func JSONL(r io.Reader, emit func(action.Event) error) error {
	return decodeJSONL(r, emit, &Diagnostics{})
}
func decodeJSONL(r io.Reader, emit func(action.Event) error, d *Diagnostics) error {
	dec := decoder(r)
	dec.DisallowUnknownFields()
	for i := 1; ; i++ {
		var record struct {
			action.Event
			Usage *struct {
				Kind   string `json:"kind"`
				Tokens *int64 `json:"tokens"`
			} `json:"usage"`
		}
		switch err := dec.Decode(&record); err {
		case io.EOF:
			if i == 1 {
				return errors.New("empty event stream")
			}
			return nil
		case nil:
		default:
			return fmt.Errorf("invalid v1 JSON at event %d", i)
		}
		d.record(false)
		if u := record.Usage; u != nil {
			if u.Tokens == nil {
				return fmt.Errorf("missing usage.tokens at event %d; omit usage if unknown", i)
			}
			record.Event.Usage = &action.Usage{Kind: u.Kind, Tokens: *u.Tokens}
		}
		if err := emit(record.Event); err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}
	}
}
