package host

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestDoNotSilentlyDropFilesFromSteer(t *testing.T) {
	l := New(Services{})
	var q Request
	if err := json.Unmarshal([]byte(`{"op":"steer","submit":{"key":"note","thread":"root","text":"note","files":{"directory":"/p","items":[{"path":"x"}]}}}`), &q); err != nil {
		t.Fatal(err)
	}
	shell := Request{Op: Steer, Submit: usecase.Submit{Key: "note", Thread: "root", Text: "note", ShellContext: "$ ls"}}
	for _, q := range []Request{q, shell} {
		if v, e := l.Call(t.Context(), q, Events{}); !errors.Is(e, usecase.ErrAttachmentDelivery) || v.Steered != nil {
			t.Fatal(v, e)
		}
	}
}
