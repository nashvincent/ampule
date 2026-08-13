package guestv1

import (
	"encoding/json"
	"errors"
)

const Version = "1"

type Kind string

const (
	KindStart             Kind = "request.start"
	KindInput             Kind = "request.input"
	KindSignal            Kind = "request.signal"
	KindEvent             Kind = "request.event"
	KindPrepareCheckpoint Kind = "checkpoint.prepare"
	KindStop              Kind = "session.stop"
)

type Envelope struct {
	Version   string          `json:"version"`
	Kind      Kind            `json:"kind"`
	MessageID string          `json:"message_id"`
	Payload   json.RawMessage `json:"payload"`
}

func (e Envelope) Validate() error {
	if e.Version != Version {
		return errors.New("unsupported guest protocol version")
	}
	if e.MessageID == "" || e.Kind == "" {
		return errors.New("message_id and kind are required")
	}
	return nil
}

type StartRequest struct {
	RequestID string          `json:"request_id"`
	Harness   string          `json:"harness"`
	Input     json.RawMessage `json:"input"`
}

type NativeEvent struct {
	RequestID string          `json:"request_id"`
	Sequence  uint64          `json:"sequence"`
	Payload   json.RawMessage `json:"payload"`
}
