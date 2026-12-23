package usecase

import (
	"maps"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

// MemoryView is the compact agent payload for memory_read and filtered memory_search.
type MemoryView struct {
	Revision uint64            `json:"revision"`
	Used     int               `json:"used"`
	Limit    int               `json:"limit"`
	Notes    map[string]string `json:"notes"`
	ReadOnly []string          `json:"read_only,omitempty"`
}

// maxSearchBytes keeps a broad memory_search within one agent tool result.
const maxSearchBytes = 32 << 10

// MemoryIndex is the compact agent payload for an unfiltered memory_search,
// or for one whose matches exceed maxSearchBytes.
type MemoryIndex struct {
	Revision uint64         `json:"revision"`
	Used     int            `json:"used"`
	Limit    int            `json:"limit"`
	Names    map[string]int `json:"names"`
	ReadOnly []string       `json:"read_only,omitempty"`
}

// MemoryReceipt is the compact agent payload for a committed memory_write.
type MemoryReceipt struct {
	Revision uint64 `json:"revision"`
	Used     int    `json:"used"`
	Limit    int    `json:"limit"`
}

func readOnlyNames(notes map[string]string, authors map[string]domain.Author) []string {
	var locked []string
	for _, k := range slices.Sorted(maps.Keys(notes)) {
		if !authors[k].Automated() {
			locked = append(locked, k)
		}
	}
	return locked
}

func memoryNotesView(full, selected domain.Memory) MemoryView {
	return MemoryView{
		Revision: full.Revision,
		Used:     full.UsedBytes(),
		Limit:    full.ByteLimit(),
		Notes:    selected.Notes,
		ReadOnly: readOnlyNames(selected.Notes, full.Authors),
	}
}

func memoryIndexView(full, selected domain.Memory) MemoryIndex {
	names := make(map[string]int, len(selected.Notes))
	for k, v := range selected.Notes {
		names[k] = len(v)
	}
	return MemoryIndex{
		Revision: full.Revision,
		Used:     full.UsedBytes(),
		Limit:    full.ByteLimit(),
		Names:    names,
		ReadOnly: readOnlyNames(selected.Notes, full.Authors),
	}
}

func memoryWriteReceipt(m domain.Memory) MemoryReceipt {
	return MemoryReceipt{
		Revision: m.Revision,
		Used:     m.UsedBytes(),
		Limit:    m.ByteLimit(),
	}
}
