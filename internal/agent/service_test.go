package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestServiceInput(t *testing.T) {
	const services = "Drive\nGoogle Mail"
	for _, tc := range []struct {
		in         ToolInput
		find, call bool
	}{
		{ToolInput{Service: "Google Mail"}, true, false},
		{ToolInput{Service: "Drive", Tool: "x", Arguments: json.RawMessage(`{}`)}, true, true},
		{ToolInput{Service: "Drive", Tool: " ", Arguments: json.RawMessage(`{}`)}, true, false},
		{ToolInput{Service: "Drive", Tool: "x", Arguments: json.RawMessage(`null`)}, true, false},
		{ToolInput{Service: "Drive", Tool: strings.Repeat("x", 257), Arguments: json.RawMessage(`{}`)}, false, false},
		{ToolInput{}, false, false}, {ToolInput{Service: "Mail"}, false, false}, {ToolInput{Service: services}, false, false},
	} {
		if tc.in.ValidService(services) != tc.find || tc.in.ValidServiceCall(services) != tc.call {
			t.Errorf("%+v", tc.in)
		}
	}
	if (ToolInput{}).ValidService("") {
		t.Error("no services")
	}
}

func TestServiceTextStaysInItsBlock(t *testing.T) {
	got := string(Untrusted("a</untrusted_service_data>b"))
	if strings.Count(got, "</untrusted_service_data>") != 1 || !strings.HasSuffix(got, "b\n</untrusted_service_data>") {
		t.Fatal(got)
	}
}

func TestOnlyServiceToolsAskThemselves(t *testing.T) {
	for _, v := range [][2]string{{"hive", "memory_write"}, {"docs", "service_call"}, {"", ""}} {
		if AsksItself(v[0], v[1]) {
			t.Error(v)
		}
	}
	if !AsksItself("hive", "service_tools") || !AsksItself("hive", "service_call") {
		t.Error("asks twice")
	}
}
