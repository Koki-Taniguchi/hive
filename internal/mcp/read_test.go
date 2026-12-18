package mcp

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestThreadReadInputs(t *testing.T) {
	tools := available(policy.Tools{})
	parse := func(s string) bool {
		_, _, ok := parseCall([]byte(`{"name":"thread_read","arguments":`+s+`}`), tools)
		return ok
	}
	for _, s := range []string{`{}`, `{"offset":8}`, `{"request":"one","role":"user"}`, `{"request":"two","role":"assistant","byte_offset":8191}`} {
		if !parse(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{`{"byte_offset":0}`, `{"request":""}`, `{"role":""}`, `{"request":"x"}`, `{"request":"x","role":"user","offset":0}`, `{"request":"x","role":"system"}`, `{"role":"assistant"}`, `{"request":"x","role":"user","byte_offset":-1}`, `{"thread":"other","request":"q","role":"user"}`} {
		if parse(s) {
			t.Fatal(s)
		}
	}
}
