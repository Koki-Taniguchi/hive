package agent

import (
	"errors"
	"fmt"
	"testing"
)

func TestConnectionLostSurvivesWrapping(t *testing.T) {
	err := fmt.Errorf("claude: %w", ErrConnectionLost)
	if !errors.Is(err, ErrConnectionLost) || err.Error() != "claude: connection to the provider was lost" {
		t.Fatal(err)
	}
	var limit *StopLimit
	if errors.As(err, &limit) || errors.Is(&StopLimit{Kind: RateLimit}, ErrConnectionLost) || errors.Is(ErrNotInstalled, ErrConnectionLost) {
		t.Fatal("conflated with another failure")
	}
}
