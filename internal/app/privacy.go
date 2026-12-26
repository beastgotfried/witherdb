package app

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/privacy"
)

func (p Project) MarshalJSON() ([]byte, error) {
	type output Project
	p.Root = privacy.Mask(p.Root)
	p.Repo = privacy.Mask(p.Repo)
	p.Dir = privacy.Mask(p.Dir)
	p.Branch = privacy.Mask(p.Branch)
	return json.Marshal(output(p))
}

// Keep real dependency paths until after freshness checks. Two private paths
// can have the same mask, so omit them rather than overwrite a different hash.
func publicFiles(files map[string]string) map[string]string {
	if files == nil {
		return nil
	}
	out := make(map[string]string, len(files))
	for name, hash := range files {
		if privacy.Mask(name) == name {
			out[name] = hash
		}
	}
	return out
}

func publicMemory(m postgres.Memory) postgres.Memory {
	m.ID = privacy.Mask(m.ID)
	m.Key = privacy.Mask(m.Key)
	m.Source = privacy.Mask(m.Source)
	m.Branch = privacy.Mask(m.Branch)
	m.Files = publicFiles(m.Files)
	m.Symbols = slices.Clone(m.Symbols)
	for i, v := range m.Symbols {
		m.Symbols[i] = privacy.Mask(v)
	}
	return m
}

func publicBranch(b postgres.Branch) postgres.Branch {
	b.Name = privacy.Mask(b.Name)
	b.Parent = privacy.Mask(b.Parent)
	b.Workflow = privacy.Mask(b.Workflow)
	return b
}

// Legacy payloads contain nested maps keyed by file name. Work on decoded
// values, never serialized JSON or the original append-only event.
func publicPayload(data json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	return maskValue(value), nil
}

func maskValue(v any) any {
	switch x := v.(type) {
	case string:
		return privacy.Mask(x)
	case []any:
		for i, item := range x {
			x[i] = maskValue(item)
		}
	case map[string]any:
		for key, item := range x {
			if privacy.Mask(key) != key {
				delete(x, key)
			} else {
				x[key] = maskValue(item)
			}
		}
	}
	return v
}
