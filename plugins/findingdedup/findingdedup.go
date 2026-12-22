// Package findingdedup provides a built-in plugin that fingerprints finding
// drafts per task to tag or suppress duplicate reports before persistence.
package findingdedup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/Autumn-27/artex/pluginrt"
)

const (
	PluginID = "finding-dedup"
	maxTasks = 128
)

// Settings configures duplicate handling behavior.
type Settings struct {
	Mode             string `json:"mode" title:"Duplicate Mode" description:"tag appends a duplicate tag; suppress skips persistence" enum:"tag,suppress"`
	IncludeParameter bool   `json:"include_parameter" title:"Include Parameter" description:"Differentiate duplicates by parameter name in addition to vulnclass and endpoint"`
}

// Manifest returns the plugin manifest for finding-dedup.
func Manifest() pluginrt.Manifest {
	return pluginrt.Manifest{
		ID:       PluginID,
		API:      "^1",
		Name:     "Finding Deduplicator",
		Summary:  "Tags or suppresses duplicate findings sharing the same vulnclass, endpoint, and parameter within a task.",
		Category: "report",
		Impacts:  []string{"finding"},
		Settings: Settings{
			Mode:             "tag",
			IncludeParameter: true,
		},
		Apply: apply,
	}
}

func apply(c *pluginrt.Ctx) error {
	cfg := c.Config()
	mode, _ := cfg["mode"].(string)
	if mode != "suppress" {
		mode = "tag"
	}
	includeParam := true
	if b, ok := cfg["include_parameter"].(bool); ok {
		includeParam = b
	}

	var (
		mu    sync.Mutex
		seen  = map[int64]map[string]string{}
		order []int64
	)

	c.OnDispose(func() {
		mu.Lock()
		clear(seen)
		order = nil
		mu.Unlock()
	})

	pluginrt.RegisterWaterfall(c, pluginrt.HookFindingRecord, 100, func(ctx context.Context, draft pluginrt.FindingDraft, next pluginrt.Next[pluginrt.FindingDraft]) (pluginrt.FindingDraft, error) {
		fp := fingerprint(draft, includeParam)

		mu.Lock()
		taskSeen, ok := seen[draft.TaskID]
		if !ok {
			if len(order) >= maxTasks {
				evict := order[0]
				order = order[1:]
				delete(seen, evict)
			}
			taskSeen = map[string]string{}
			seen[draft.TaskID] = taskSeen
			order = append(order, draft.TaskID)
		}
		origName, dup := taskSeen[fp]
		if !dup {
			taskSeen[fp] = draft.Name
		}
		mu.Unlock()

		if dup {
			if mode == "suppress" {
				draft.Suppress = true
				draft.SuppressNote = fmt.Sprintf("duplicate of %q (fp=%s)", origName, fp)
				c.Trace(pluginrt.TraceEntry{
					PluginID: PluginID,
					Hook:     pluginrt.HookFindingRecord.Name,
					TaskID:   draft.TaskID,
					Outcome:  pluginrt.TraceBlocked,
					Summary:  fmt.Sprintf("suppressed duplicate %q (%s)", draft.Name, fp),
				})
				return draft, nil
			}
			if !slices.Contains(draft.Tags, "duplicate") {
				draft.Tags = append(draft.Tags, "duplicate")
			}
			c.Trace(pluginrt.TraceEntry{
				PluginID: PluginID,
				Hook:     pluginrt.HookFindingRecord.Name,
				TaskID:   draft.TaskID,
				Outcome:  pluginrt.TraceModified,
				Summary:  fmt.Sprintf("tagged duplicate %q of %q (%s)", draft.Name, origName, fp),
			})
		}
		return next(ctx, draft)
	})

	return nil
}

func fingerprint(d pluginrt.FindingDraft, includeParam bool) string {
	ep := normalizeEndpoint(d.Endpoint)
	if ep == "" {
		ep = strings.ToLower(strings.TrimSpace(d.Name))
	}
	parts := []string{
		strings.ToLower(strings.TrimSpace(d.VulnClass)),
		ep,
	}
	if includeParam {
		parts = append(parts, strings.ToLower(strings.TrimSpace(d.Parameter)))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

func normalizeEndpoint(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return strings.ToLower(s)
	}
	if u.Host == "" && u.Path == "" {
		return strings.ToLower(s)
	}
	return strings.ToLower(u.Host) + u.Path
}
