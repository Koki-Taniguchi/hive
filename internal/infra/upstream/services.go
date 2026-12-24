package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
)

const serviceToolsAge = 7 * 24 * time.Hour

type savedTools struct {
	Saved time.Time           `json:"saved"`
	Tools []agent.ServiceTool `json:"tools"`
}

// ServiceTools stores the tool definitions of connectors, but no user data.
type ServiceTools struct {
	Dir string
	Now func() time.Time
}

func (s ServiceTools) file(provider, id string) string {
	sum := sha256.Sum256([]byte(provider + "\x00" + id))
	return hex.EncodeToString(sum[:16]) + ".json"
}

func (s ServiceTools) LoadServiceTools(provider, id string) []agent.ServiceTool {
	var v savedTools
	if (private.Store{Dir: s.Dir}).Read(s.file(provider, id), &v) != nil || s.Now().Sub(v.Saved) > serviceToolsAge {
		return nil
	}
	return v.Tools
}

func (s ServiceTools) SaveServiceTools(provider, id string, tools []agent.ServiceTool) {
	name := s.file(provider, id)
	_ = (private.Store{Dir: s.Dir}).Locked(context.Background(), name, func(d private.Document) error {
		return d.Write(savedTools{Saved: s.Now(), Tools: tools})
	})
}
